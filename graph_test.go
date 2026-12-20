package monty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runSnippet(t *testing.T, code string, opts RunOptions) Value {
	t.Helper()
	names := make([]string, 0, len(opts.Inputs))
	for name := range opts.Inputs {
		names = append(names, name)
	}
	slices.Sort(names)
	runner, err := New(code, CompileOptions{Inputs: names, ScriptName: "bridge.py"})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	value, err := runner.Run(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestGraphSharingAndMalformedReferences(t *testing.T) {
	var registry receiverRegistry
	shared := List(Int(1))
	for range 50 {
		shared = List(shared, shared)
	}
	encoded, err := registry.encode(shared)
	if err != nil || len(encoded.Nodes) != 52 {
		t.Fatalf("nodes=%d err=%v", len(encoded.Nodes), err)
	}
	decoded, err := encoded.toPublic()
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		items := decoded.Raw().([]Value)
		if items[0].identity == nil || items[0].identity != items[1].identity {
			t.Fatal("lost shared child")
		}
		decoded = items[0]
	}
	for _, bad := range []wireValue{
		{},
		{Nodes: []wireNode{{Kind: wireValueList, Items: []uint32{0}}}},
		{Nodes: []wireNode{{Kind: wireValueNone}}, Root: 1},
		{Nodes: []wireNode{{Kind: 255}}},
		{Nodes: []wireNode{{Kind: wireValueInstance}}},
	} {
		if _, err := bad.toPublic(); err == nil {
			t.Fatalf("accepted invalid graph: %+v", bad)
		}
	}
	cyclic := List(None())
	cyclic.Raw().([]Value)[0] = cyclic
	if _, err := registry.encode(cyclic); err == nil {
		t.Fatal("accepted cyclic input")
	}
}

func TestMontyScalarGraphRoundTrip(t *testing.T) {
	zero := math.Copysign(0, -1)
	utc := int32(0)
	name := "UTC"
	clock := Time{Hour: 12, Minute: 34, Second: 56, Microsecond: 123456, Fold: 1, OffsetSeconds: &utc, TimezoneName: &name}
	input := TupleValue(NotImplemented(), Complex(complex(zero, -3)), Float(zero), TimeValue(clock), DecimalValue("-0.1200"), Bytes([]byte{0, 128, 255}))
	result := runSnippet(t, "x", RunOptions{Inputs: map[string]Value{"x": input}})
	items := result.Raw().(Tuple)
	if len(items) != 6 || items[0].Kind() != "not_implemented" {
		t.Fatalf("tuple = %v", items)
	}
	if c, ok := items[1].Complex(); !ok || !math.Signbit(real(c)) || imag(c) != -3 || !math.Signbit(items[2].Raw().(float64)) {
		t.Fatalf("signed zeros lost: %v", items)
	}
	if got, ok := items[3].Time(); !ok || !reflect.DeepEqual(got, clock) {
		t.Fatalf("clock = %+v, want %+v", got, clock)
	}
	if got, ok := items[4].Decimal(); !ok || got != "-0.1200" {
		t.Fatalf("decimal = %v", items[4])
	}
	if !bytes.Equal(items[5].Raw().([]byte), []byte{0, 128, 255}) {
		t.Fatalf("bytes = %v", items[5])
	}
}

func TestMontyJSONVariants(t *testing.T) {
	class, _ := ClassValue(Class{Name: "Widget", Equality: "fields", EqualityFields: []string{"x"}, Hash: "unhashable"}).Class()
	for _, original := range []Value{NotImplemented(), Complex(1 - 2i), TimeValue(Time{Hour: 5, Fold: 1}), DecimalValue("1.200"),
		ClassValue(class), InstanceValue(Instance{Class: class}), ModuleValue(Module{Name: "example"}), FunctionValue(Function{Name: "delayed", Async: true})} {
		data, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Value
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		if !reflect.DeepEqual(original, decoded) {
			t.Errorf("%s: %+v != %+v", data, original, decoded)
		}
	}
}

func TestHostMethodRoutingAndSourcePositions(t *testing.T) {
	point, _ := ClassValue(Class{Name: "Point"}).Class()
	newPoint := func(x int64) Value {
		return InstanceValue(Instance{Class: point, Methods: map[string]MethodHandler{
			"add": func(_ context.Context, call Call) (Result, error) {
				self, ok := call.Args[0].Instance()
				if !ok || call.ObjectID != self.ID || !call.IsMethodCall || len(call.Args) != 2 || call.Position.End <= call.Position.Start {
					t.Fatalf("bad method dispatch %+v", call)
				}
				return Return(Int(x + call.Args[1].Raw().(int64))), nil
			},
		}})
	}
	repl, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	_, err = repl.FeedRun(t.Context(), "points = [p[0], create()]", FeedOptions{
		Inputs:    map[string]Value{"p": List(newPoint(10))},
		Functions: map[string]ExternalFunction{"create": func(context.Context, Call) (Result, error) { return Return(newPoint(30)), nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := repl.FeedRun(t.Context(), "points[0].add(1) + points[1].add(1)", FeedOptions{})
	if err != nil || out.Raw() != int64(42) {
		t.Fatalf("method result = %v, %v", out, err)
	}
}

func TestCallbacksShareGraph(t *testing.T) {
	const code = "x = ['é']\ncheck(x, x, other=x)"
	result := runSnippet(t, code, RunOptions{Functions: map[string]ExternalFunction{
		"check": func(_ context.Context, c Call) (Result, error) {
			if len(c.Args) != 2 || len(c.Kwargs) != 1 || c.Args[0].identity == nil || c.Args[1].identity != c.Args[0].identity || c.Kwargs[0].Value.identity != c.Args[0].identity {
				t.Fatalf("lost shared args: %+v", c)
			}
			if c.Position.Filename != "bridge.py" || int(c.Position.Start) != strings.Index(code, "check") || int(c.Position.End) != len(code) {
				t.Fatalf("position = %+v", c.Position)
			}
			return Return(Int(42)), nil
		},
	}})
	if result.Raw() != int64(42) {
		t.Fatalf("result = %v", result)
	}
}

func TestInvalidCallbackRestoresRepl(t *testing.T) {
	repl, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	cyclic := List(None())
	cyclic.Raw().([]Value)[0] = cyclic
	_, err = repl.FeedRun(t.Context(), "f()", FeedOptions{Functions: map[string]ExternalFunction{"f": func(context.Context, Call) (Result, error) { return Return(cyclic), nil }}})
	if err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatalf("callback error = %v", err)
	}
	if out, err := repl.FeedRun(t.Context(), "6*7", FeedOptions{}); err != nil || out.Raw() != int64(42) {
		t.Fatalf("recovery = %v, %v", out, err)
	}
}

func TestModuleImportAndNoHandler(t *testing.T) {
	result := runSnippet(t, "import custom\ncustom.answer", RunOptions{OS: func(_ context.Context, c OSCall) (Result, error) {
		if c.Function != OSImport {
			return NotHandled(), nil
		}
		return Return(ModuleValue(Module{Name: "custom", Attrs: Dict{{Key: String("answer"), Value: Int(42)}}})), nil
	}})
	if result.Raw() != int64(42) {
		t.Fatalf("module result = %v", result)
	}
	result = runSnippet(t, "try:\n    import missing_module\nexcept ModuleNotFoundError:\n    found = False\nfound", RunOptions{})
	if result.Raw() != false {
		t.Fatalf("missing import = %v", result)
	}
}

func TestSystemSleepAndLimits(t *testing.T) {
	result := runSnippet(t, "import asyncio\nawait asyncio.sleep(0.001, result=42)", RunOptions{})
	if result.Raw() != int64(42) {
		t.Fatalf("async sleep = %v", result)
	}
	runner, err := New("import time\ntime.sleep(1)", CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	_, err = runner.Run(t.Context(), RunOptions{Limits: &ResourceLimits{MaxTotalSleep: time.Millisecond}})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "sleep") {
		t.Fatalf("sleep budget error = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = runner.Run(ctx, RunOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sleep cancellation = %v", err)
	}
}

type countedWaiter struct {
	calls atomic.Int32
	block chan struct{}
}

func (w *countedWaiter) Wait(ctx context.Context) Result {
	w.calls.Add(1)
	select {
	case <-ctx.Done():
	case <-w.block:
	}
	return Return(None())
}

func TestFutureStartsOnceAcrossSuspensions(t *testing.T) {
	fast, slow := &countedWaiter{block: make(chan struct{})}, &countedWaiter{block: make(chan struct{})}
	close(fast.block)
	waiters := map[uint32]Waiter{1: fast, 2: slow}
	outcomes := make(chan waitOutcome)
	results, err := waitForFutureResults(t.Context(), []uint32{1, 2}, waiters, outcomes)
	if _, ok := results[1]; !ok || err != nil {
		t.Fatalf("first = %v %v", results, err)
	}
	close(slow.block)
	results, err = waitForFutureResults(t.Context(), []uint32{2}, waiters, outcomes)
	if _, ok := results[2]; !ok || err != nil || slow.calls.Load() != 1 {
		t.Fatalf("second = %v %v, slow called %d times", results, err, slow.calls.Load())
	}
}

func TestOldRunnerStateRejected(t *testing.T) {
	runner, err := New("6 * 7", CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := runner.Dump()
	runner.Close()
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := unmarshalWire(state, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope["version"] = uint32(1)
	old, err := marshalWire(envelope)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRunner(old)
	if err == nil {
		loaded.Close()
		t.Fatal("accepted v1 runner")
	}
	if !strings.Contains(err.Error(), "state version 1") {
		t.Fatalf("wrong error = %v", err)
	}
}

func TestReplLimitRestoresLastIdleCheckpoint(t *testing.T) {
	repl, err := NewRepl(ReplOptions{Limits: &ResourceLimits{MaxTurnDuration: 100 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	if _, err := repl.FeedRun(t.Context(), "x = 42", FeedOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := repl.FeedRun(t.Context(), "x = 0\nwhile True:\n    pass", FeedOptions{}); err == nil {
		t.Fatal("ignored turn limit")
	}
	out, err := repl.FeedRun(t.Context(), "x", FeedOptions{})
	if err != nil || out.Raw() != int64(42) {
		t.Fatalf("checkpoint = %v, %v", out, err)
	}
}

func TestTypeCheckFormatsSelectedBeforeChecking(t *testing.T) {
	const code = "x: int = 'bad'"
	var typing *TypingError
	runner, err := New(code, CompileOptions{TypeCheckFormat: "json"})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if err := runner.TypeCheck(""); !errors.As(err, &typing) || !json.Valid([]byte(typing.Error())) {
		t.Fatalf("runner diagnostics = %v", err)
	}
	repl, err := NewRepl(ReplOptions{TypeCheck: true, TypeCheckFormat: "json"})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	if _, err := repl.FeedRun(t.Context(), code, FeedOptions{}); !errors.As(err, &typing) || !json.Valid([]byte(typing.Display("json", false))) {
		t.Fatalf("REPL diagnostics = %v", err)
	}
}

func TestSuspensionBudget(t *testing.T) {
	runner, err := New("f()\nf()\nf()", CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	calls := 0
	_, err = runner.Run(t.Context(), RunOptions{
		Limits:    &ResourceLimits{MaxSuspensions: 1},
		Functions: map[string]ExternalFunction{"f": func(context.Context, Call) (Result, error) { calls++; return Return(None()), nil }},
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "suspension") || calls > 1 {
		t.Fatalf("budget error = %v, calls = %d", err, calls)
	}
}

func TestReplSnapshotCloseRestoresCheckpoint(t *testing.T) {
	repl, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	if _, err := repl.FeedRun(t.Context(), "kept = 42", FeedOptions{}); err != nil {
		t.Fatal(err)
	}
	progress, err := repl.FeedStart(t.Context(), "kept = 1\nexternal()", FeedStartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pending, ok := progress.(*Snapshot)
	if !ok {
		t.Fatalf("expected suspended callback, got %T", progress)
	}
	if err := pending.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pending.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := pending.ResumeReturn(t.Context(), None()); !errors.Is(err, ErrClosed) {
		t.Fatalf("resuming abandoned call: %v", err)
	}
	out, err := repl.FeedRun(t.Context(), "kept", FeedOptions{})
	if err != nil || out.Raw() != int64(42) {
		t.Fatalf("abandon returned %v, %v", out, err)
	}
}

func TestSnapshotTimedelta(t *testing.T) {
	repl, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	checkSnapshotTimedelta(t, repl)
}

func TestSharedClassNodeAndLegacyHostMethods(t *testing.T) {
	classValue := ClassValue(Class{Name: "Point"})
	class, _ := classValue.Class()
	var receivers receiverRegistry
	graph, err := receivers.encode(List(classValue, InstanceValue(Instance{Class: class}), InstanceValue(Instance{Class: class})))
	if err != nil || len(graph.Nodes) != 4 || graph.Nodes[1].Class == nil || graph.Nodes[2].Class == nil ||
		*graph.Nodes[1].Class != 0 || *graph.Nodes[2].Class != 0 {
		t.Fatalf("shared class graph: %+v, %v", graph, err)
	}

	const typeID = uint64(0xfedcba9876543210)
	point := DataclassValue(Dataclass{
		Name: "Point", TypeID: typeID, FieldNames: []string{"x"}, Frozen: true,
		Attrs: Dict{{Key: String("x"), Value: Int(40)}},
		Methods: map[string]MethodHandler{
			"shift": func(_ context.Context, call Call) (Result, error) {
				self, ok := call.Args[0].Dataclass()
				if !ok || self.TypeID != typeID || !self.Frozen || self.ID != call.ObjectID || !slices.Equal(self.FieldNames, []string{"x"}) {
					t.Fatalf("legacy self: %+v", call)
				}
				return Return(Int(self.Attrs[0].Value.Raw().(int64) + call.Args[1].Raw().(int64))), nil
			},
		},
	})
	inputs := map[string]Value{"point": point}
	result := runSnippet(t, "point, point.shift(2)", RunOptions{Inputs: inputs}).Raw().(Tuple)
	obj, ok := result[0].Instance()
	legacy, _ := point.Dataclass()
	if !ok || obj.ID != legacy.ID || !obj.Class.HostDefined || !obj.Class.IsDataclass || obj.Class.Name != "Point" || result[1].Raw() != int64(42) {
		t.Fatalf("legacy result: %+v", result)
	}

	runner, err := New("point.shift(2)", CompileOptions{Inputs: []string{"point"}})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	progress, err := runner.Start(t.Context(), StartOptions{Inputs: inputs})
	if err != nil {
		t.Fatal(err)
	}
	call, ok := progress.(*Snapshot)
	if !ok {
		t.Fatalf("got %T, expected a method call", progress)
	}
	defer call.Close()
	if !call.IsMethodCall || call.ObjectID != legacy.ID || len(call.Args) != 1 || call.Args[0].Raw() != int64(2) {
		t.Fatalf("low-level call: %+v", call)
	}
}

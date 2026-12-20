package monty

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLazyAttributeLookup(t *testing.T) {
	// A property that raises must propagate through hasattr and getattr,
	// including when the caller provided a default for missing attributes.
	const code = `
assert point.dimensions == 2
assert point.dimensions == 2
assert getattr(point, "absent", 42) == 42
assert not hasattr(point, "absent")
for read in [lambda: point.boom, lambda: hasattr(point, "boom"), lambda: getattr(point, "boom", 1)]:
    try:
        read()
        assert False
    except KeyError as e:
        assert str(e) == "'boom'"
constant + point.dimensions`
	value := InstanceValue(Instance{Class: Class{Name: "Point"}})
	obj, _ := value.Instance()
	reads := map[string]int{}
	result := runSnippet(t, code, RunOptions{
		Inputs: map[string]Value{"point": value},
		Functions: map[string]ExternalFunction{"absent": func(context.Context, Call) (Result, error) {
			t.Fatal("lazy attribute resolved as global")
			return Result{}, nil
		}},
		Lookup: func(_ context.Context, q NameLookup) (Result, error) {
			if q.Position.Filename != "bridge.py" || q.Position.End <= q.Position.Start {
				t.Fatalf("lookup position: %+v", q)
			}
			reads[q.VariableName]++
			if q.ObjectID == "" && q.VariableName == "constant" {
				return Return(Int(40)), nil
			}
			if q.ObjectID != obj.ID {
				t.Fatalf("lookup receiver: %+v", q)
			}
			switch q.VariableName {
			case "dimensions":
				return Return(Int(2)), nil
			case "boom":
				return Raise(Exception{Type: "KeyError", Arg: &q.VariableName}), nil
			default:
				return NotHandled(), nil
			}
		},
	})
	if result.Raw() != int64(42) || reads["dimensions"] != 3 || reads["boom"] != 3 || reads["absent"] != 2 {
		t.Fatalf("result %v, reads %v", result, reads)
	}
}

func TestResumeLookupExceptionAfterRestore(t *testing.T) {
	r, err := New("try:\n    value = missing\nexcept LookupError:\n    value = 42\nvalue", CompileOptions{ScriptName: "lookup.py"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p, err := r.Start(t.Context(), StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lookup := p.(*NameLookupSnapshot)
	dump, err := lookup.Dump()
	if err != nil {
		t.Fatal(err)
	}
	if err = lookup.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := LoadSnapshot(dump)
	if err != nil {
		t.Fatal(err)
	}
	lookup = restored.(*NameLookupSnapshot)
	defer lookup.Close()
	if lookup.VariableName != "missing" || lookup.ObjectID != "" || lookup.Position.Filename != "lookup.py" {
		t.Fatalf("restored lookup %+v", lookup)
	}
	done, err := lookup.ResumeException(t.Context(), Exception{Type: "LookupError"})
	if err != nil || done.(*Complete).Output.Raw() != int64(42) {
		t.Fatalf("resume = %v, %v", done, err)
	}
}

func TestFeedLookupErrorAndRecovery(t *testing.T) {
	r, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	result, err := r.FeedRun(t.Context(), "try:\n    unavailable\nexcept RuntimeError as e:\n    message=str(e)\nmessage", FeedOptions{
		Lookup: func(context.Context, NameLookup) (Result, error) { return Result{}, errors.New("source offline") },
	})
	if err != nil || result.String() != "source offline" {
		t.Fatalf("host error = %v, %v", result, err)
	}
	_, err = r.FeedRun(t.Context(), "pending", FeedOptions{Lookup: func(context.Context, NameLookup) (Result, error) { return Pending(nil), nil }})
	if err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("invalid lookup = %v", err)
	}
	result, err = r.FeedRun(t.Context(), "message", FeedOptions{})
	if err != nil || result.String() != "source offline" {
		t.Fatalf("recovery = %v, %v", result, err)
	}
}

func TestNamedTimeZoneSurvivesRestore(t *testing.T) {
	const code = "import time\ntime.localtime(0).tm_hour"
	r, err := New(code, CompileOptions{TimeZone: "America/New_York"})
	if err != nil {
		t.Fatal(err)
	}
	dump, err := r.Dump()
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	r, err = LoadRunner(dump)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	v, err := r.Run(t.Context(), RunOptions{})
	if err != nil || v.Raw() != int64(19) {
		t.Fatalf("runner hour %v, %v", v, err)
	}
	repl, err := NewRepl(ReplOptions{TimeZone: "Asia/Kathmandu"})
	if err != nil {
		t.Fatal(err)
	}
	dump, err = repl.Dump()
	repl.Close()
	if err != nil {
		t.Fatal(err)
	}
	repl, err = LoadRepl(dump)
	if err != nil {
		t.Fatal(err)
	}
	defer repl.Close()
	v, err = repl.FeedRun(t.Context(), code, FeedOptions{})
	if err != nil || v.Raw() != int64(5) {
		t.Fatalf("repl hour %v, %v", v, err)
	}
	if r, err := New("1", CompileOptions{TimeZone: "Not/A_Zone"}); err == nil {
		r.Close()
		t.Fatal("invalid zone accepted")
	}
	if s, err := NewRepl(ReplOptions{TimeZone: "Not/A_Zone"}); err == nil {
		s.Close()
		t.Fatal("invalid REPL zone accepted")
	}
}

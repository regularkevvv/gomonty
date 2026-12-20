package monty

import (
	"time"

	"github.com/vmihailenco/msgpack/v5"

	"github.com/regularkevvv/gomonty/internal/ffi"
)

const wireVersion = ffi.WireVersion

const (
	wireValueNone uint8 = iota
	wireValueEllipsis
	wireValueBool
	wireValueInt
	wireValueBigInt
	wireValueFloat
	wireValueString
	wireValueBytes
	wireValueList
	wireValueTuple
	wireValueNamedTuple
	wireValueDict
	wireValueSet
	wireValueFrozenSet
	wireValueException
	wireValuePath
	_ // v1 dataclass
	wireValueFunction
	wireValueRepr
	wireValueCycle
	wireValueDate
	wireValueDateTime
	wireValueTimeDelta
	wireValueTimeZone
	wireValueType
	wireValueBuiltinFunction
	wireValueFileHandle
	wireValueNotImplemented
	wireValueComplex
	wireValueDecimal
	wireValueTime
	wireValueClass
	wireValueInstance
	wireValueModule
)

const (
	wireCallResultReturn uint8 = iota
	wireCallResultException
	wireCallResultPending
	wireCallResultNotHandled
	wireCallResultNotFound
)

const (
	wireLookupResultValue uint8 = iota
	wireLookupResultUndefined
)

const (
	wireProgressFunctionCall uint8 = iota
	wireProgressNameLookup
	wireProgressFuture
	wireProgressComplete
)

type wireCompileOptions struct {
	Version                  uint32   `msgpack:"version"`
	ScriptName               *string  `msgpack:"script_name,omitempty"`
	Inputs                   []string `msgpack:"inputs,omitempty"`
	TypeCheck                bool     `msgpack:"type_check,omitempty"`
	TypeCheckStubs           *string  `msgpack:"type_check_stubs,omitempty"`
	TypeCheckFormat          string   `msgpack:"type_check_format,omitempty"`
	TypeCheckColor           bool     `msgpack:"type_check_color,omitempty"`
	AssertMessageAnnotations *uint32  `msgpack:"assert_message_annotations,omitempty"`
}

type wireResourceLimits struct {
	Version           uint32        `msgpack:"version"`
	MaxAllocations    *int          `msgpack:"max_allocations,omitempty"`
	MaxFeedDuration   time.Duration `msgpack:"max_feed_duration_ns,omitempty"`
	MaxTurnDuration   time.Duration `msgpack:"max_turn_duration_ns,omitempty"`
	MaxTotalSleep     time.Duration `msgpack:"max_total_sleep_ns,omitempty"`
	MaxSuspensions    *int          `msgpack:"max_suspensions,omitempty"`
	MaxMemory         *int          `msgpack:"max_memory,omitempty"`
	GCInterval        *int          `msgpack:"gc_interval,omitempty"`
	MaxRecursionDepth *int          `msgpack:"max_recursion_depth,omitempty"`
}

type wireStartOptions struct {
	Version uint32               `msgpack:"version"`
	Inputs  map[string]wireValue `msgpack:"inputs,omitempty"`
	Limits  *wireResourceLimits  `msgpack:"limits,omitempty"`
}

type wireReplOptions struct {
	Version                  uint32              `msgpack:"version"`
	ScriptName               *string             `msgpack:"script_name,omitempty"`
	Limits                   *wireResourceLimits `msgpack:"limits,omitempty"`
	TypeCheck                bool                `msgpack:"type_check,omitempty"`
	TypeCheckStubs           *string             `msgpack:"type_check_stubs,omitempty"`
	TypeCheckFormat          string              `msgpack:"type_check_format,omitempty"`
	TypeCheckColor           bool                `msgpack:"type_check_color,omitempty"`
	AssertMessageAnnotations *uint32             `msgpack:"assert_message_annotations,omitempty"`
}

type wireFeedOptions struct {
	Version       uint32               `msgpack:"version"`
	Inputs        map[string]wireValue `msgpack:"inputs,omitempty"`
	SkipTypeCheck bool                 `msgpack:"skip_type_check,omitempty"`
}

const (
	wirePrintStdout uint8 = iota
	wirePrintStderr
)

type wirePrint struct {
	Stream uint8  `msgpack:"stream"`
	Text   string `msgpack:"text"`
}

type wireCallResult struct {
	Kind  uint8      `msgpack:"kind"`
	Value *wireValue `msgpack:"value,omitempty"`
	Type  string     `msgpack:"exc_type,omitempty"`
	Arg   *string    `msgpack:"arg,omitempty"`
}

type wireLookupResult struct {
	Kind  uint8      `msgpack:"kind"`
	Value *wireValue `msgpack:"value,omitempty"`
}

type wireFutureResults struct {
	Version uint32                    `msgpack:"version"`
	Results map[uint32]wireCallResult `msgpack:"results"`
}

type wireProgressPayload struct {
	AllowEagerAwait bool           `msgpack:"allow_eager_await,omitempty"`
	Variant         uint8          `msgpack:"variant"`
	Version         uint32         `msgpack:"version"`
	ScriptName      string         `msgpack:"script_name,omitempty"`
	IsRepl          bool           `msgpack:"is_repl,omitempty"`
	IsOSFunction    bool           `msgpack:"is_os_function,omitempty"`
	FunctionName    string         `msgpack:"function_name,omitempty"`
	Call            *wireCallArgs  `msgpack:"call,omitempty"`
	ObjectID        string         `msgpack:"object_id,omitempty"`
	Position        SourceRange    `msgpack:"position,omitempty"`
	SleepNS         *time.Duration `msgpack:"sleep_ns,omitempty"`
	CallID          uint32         `msgpack:"call_id,omitempty"`
	VariableName    string         `msgpack:"variable_name,omitempty"`
	PendingCallIDs  []uint32       `msgpack:"pending_call_ids,omitempty"`
	Output          *wireValue     `msgpack:"output,omitempty"`
}

func marshalWire(value any) ([]byte, error) {
	return msgpack.Marshal(value)
}

func unmarshalWire(data []byte, target any) error {
	return msgpack.Unmarshal(data, target)
}

func newWireCompileOptions(opts CompileOptions) wireCompileOptions {
	return wireCompileOptions{
		Version:                  wireVersion,
		ScriptName:               optionalString(opts.ScriptName),
		Inputs:                   opts.Inputs,
		TypeCheck:                opts.TypeCheck,
		TypeCheckStubs:           optionalString(opts.TypeCheckStubs),
		TypeCheckFormat:          opts.TypeCheckFormat,
		TypeCheckColor:           opts.TypeCheckColor,
		AssertMessageAnnotations: optionalAssertMessageAnnotations(opts.AssertMessageAnnotations),
	}
}

func newWireStartOptions(opts StartOptions, receivers receiverRegistry) (wireStartOptions, error) {
	inputs, err := receivers.encodeMap(opts.Inputs)
	if err != nil {
		return wireStartOptions{}, err
	}
	return wireStartOptions{
		Version: wireVersion,
		Inputs:  inputs,
		Limits:  newWireResourceLimits(opts.Limits),
	}, nil
}

func newWireReplOptions(opts ReplOptions) wireReplOptions {
	return wireReplOptions{
		Version:                  wireVersion,
		ScriptName:               optionalString(opts.ScriptName),
		Limits:                   newWireResourceLimits(opts.Limits),
		TypeCheck:                opts.TypeCheck,
		TypeCheckStubs:           optionalString(opts.TypeCheckStubs),
		TypeCheckFormat:          opts.TypeCheckFormat,
		TypeCheckColor:           opts.TypeCheckColor,
		AssertMessageAnnotations: optionalAssertMessageAnnotations(opts.AssertMessageAnnotations),
	}
}

func newWireFeedOptions(opts FeedStartOptions, receivers receiverRegistry) (wireFeedOptions, error) {
	inputs, err := receivers.encodeMap(opts.Inputs)
	if err != nil {
		return wireFeedOptions{}, err
	}
	return wireFeedOptions{
		Version:       wireVersion,
		Inputs:        inputs,
		SkipTypeCheck: opts.SkipTypeCheck,
	}, nil
}

func newWireCallResult(result Result, receivers receiverRegistry) (wireCallResult, error) {
	switch {
	case result.kind == resultKindNotFound:
		return wireCallResult{Kind: wireCallResultNotFound}, nil
	case result.IsNotHandled():
		return wireCallResult{Kind: wireCallResultNotHandled}, nil
	case result.wirePending():
		return wireCallResult{Kind: wireCallResultPending}, nil
	case result.wireException() != nil:
		exception := result.wireException()
		return wireCallResult{
			Kind: wireCallResultException,
			Type: exception.Type,
			Arg:  exception.Arg,
		}, nil
	default:
		value, err := receivers.encode(result.wireValue())
		if err != nil {
			return wireCallResult{}, err
		}
		return wireCallResult{
			Kind:  wireCallResultReturn,
			Value: &value,
		}, nil
	}
}

func newWireLookupResult(value Value, receivers receiverRegistry) (wireLookupResult, error) {
	wireValue, err := receivers.encode(value)
	if err != nil {
		return wireLookupResult{}, err
	}
	return wireLookupResult{
		Kind:  wireLookupResultValue,
		Value: &wireValue,
	}, nil
}

func newWireFutureResults(results map[uint32]Result, receivers receiverRegistry) (wireFutureResults, error) {
	wireResults := make(map[uint32]wireCallResult, len(results))
	for callID, result := range results {
		wireResult, err := newWireCallResult(result, receivers)
		if err != nil {
			return wireFutureResults{}, err
		}
		wireResults[callID] = wireResult
	}
	return wireFutureResults{
		Version: wireVersion,
		Results: wireResults,
	}, nil
}

func newWireResourceLimits(limits *ResourceLimits) *wireResourceLimits {
	if limits == nil {
		return nil
	}
	return &wireResourceLimits{
		MaxFeedDuration:   limits.MaxDuration,
		MaxTurnDuration:   limits.MaxTurnDuration,
		MaxTotalSleep:     limits.MaxTotalSleep,
		MaxSuspensions:    optionalInt(limits.MaxSuspensions),
		Version:           wireVersion,
		MaxAllocations:    optionalInt(limits.MaxAllocations),
		MaxMemory:         optionalInt(limits.MaxMemory),
		GCInterval:        optionalInt(limits.GCInterval),
		MaxRecursionDepth: optionalInt(limits.MaxRecursionDepth),
	}
}

func optionalAssertMessageAnnotations(value *AssertMessageAnnotations) *uint32 {
	if value == nil {
		return nil
	}
	maxBytes := uint32(*value)
	return &maxBytes
}

func (receivers receiverRegistry) encodeMap(values map[string]Value) (map[string]wireValue, error) {
	if len(values) == 0 {
		return nil, nil
	}
	wireValues := make(map[string]wireValue, len(values))
	for key, value := range values {
		wireValue, err := receivers.encode(value)
		if err != nil {
			return nil, err
		}
		wireValues[key] = wireValue
	}
	return wireValues, nil
}

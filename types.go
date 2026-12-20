package monty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

// ValueKind identifies the Monty value variant held by a Value.
type ValueKind string

const (
	valueKindNone           ValueKind = "none"
	valueKindEllipsis       ValueKind = "ellipsis"
	valueKindBool           ValueKind = "bool"
	valueKindInt            ValueKind = "int"
	valueKindBigInt         ValueKind = "big_int"
	valueKindFloat          ValueKind = "float"
	valueKindString         ValueKind = "string"
	valueKindBytes          ValueKind = "bytes"
	valueKindList           ValueKind = "list"
	valueKindTuple          ValueKind = "tuple"
	valueKindNamedTuple     ValueKind = "named_tuple"
	valueKindDict           ValueKind = "dict"
	valueKindSet            ValueKind = "set"
	valueKindFrozenSet      ValueKind = "frozen_set"
	valueKindException      ValueKind = "exception"
	valueKindPath           ValueKind = "path"
	valueKindDataclass      ValueKind = "dataclass"
	valueKindFunction       ValueKind = "function"
	valueKindRepr           ValueKind = "repr"
	valueKindCycle          ValueKind = "cycle"
	valueKindDate           ValueKind = "date"
	valueKindDateTime       ValueKind = "datetime"
	valueKindTimeDelta      ValueKind = "timedelta"
	valueKindTimeZone       ValueKind = "timezone"
	valueKindType           ValueKind = "type"
	valueKindBuiltin        ValueKind = "builtin_function"
	valueKindFileHandle     ValueKind = "file_handle"
	valueKindNotImplemented ValueKind = "not_implemented"
	valueKindComplex        ValueKind = "complex"
	valueKindTime           ValueKind = "time"
	valueKindDecimal        ValueKind = "decimal"
	valueKindClass          ValueKind = "class"
	valueKindInstance       ValueKind = "instance"
	valueKindModule         ValueKind = "module"
)

// Value is the public tagged union used by the Go bindings.
//
// Primitive Go values round-trip directly where safe:
// `nil`, `bool`, signed integers, `float64`, `string`, and `[]byte`.
// Non-native Monty shapes remain explicit through helper structs such as
// Dict, Tuple, NamedTuple, Path, Dataclass, Function, and Exception.
type Value struct {
	kind ValueKind
	data any
	// Copies of one aggregate share this token. The wire encoder uses it to
	// emit a single node even if a sub-object is referenced many times.
	identity *byte
}

func aggregate(kind ValueKind, data any) Value {
	return Value{kind: kind, data: data, identity: new(byte)}
}

// Pair preserves insertion order and non-string keys for dict-like values.
type Pair struct {
	Key   Value `json:"key"`
	Value Value `json:"value"`
}

// Dict preserves insertion order and non-string keys.
type Dict []Pair

// Tuple is the explicit tuple shape used by the bindings.
type Tuple []Value

// Set is the explicit set shape used by the bindings.
type Set []Value

// FrozenSet is the explicit frozenset shape used by the bindings.
type FrozenSet []Value

// Date represents a Python datetime.date value.
type Date struct {
	Year  int32 `json:"year"`
	Month uint8 `json:"month"`
	Day   uint8 `json:"day"`
}

// DateTime represents a Python datetime.datetime value.
type DateTime struct {
	Year          int32   `json:"year"`
	Month         uint8   `json:"month"`
	Day           uint8   `json:"day"`
	Hour          uint8   `json:"hour"`
	Minute        uint8   `json:"minute"`
	Second        uint8   `json:"second"`
	Microsecond   uint32  `json:"microsecond"`
	OffsetSeconds *int32  `json:"offset_seconds,omitempty"`
	TimezoneName  *string `json:"timezone_name,omitempty"`
}

// TimeDelta represents a Python datetime.timedelta value.
type TimeDelta struct {
	Days         int32 `json:"days"`
	Seconds      int32 `json:"seconds"`
	Microseconds int32 `json:"microseconds"`
}

// TimeZone represents a Python datetime.timezone fixed-offset value.
type TimeZone struct {
	OffsetSeconds int32   `json:"offset_seconds"`
	Name          *string `json:"name,omitempty"`
}

// NamedTuple carries the explicit named-tuple wire shape.
type NamedTuple struct {
	TypeName   string   `json:"type_name"`
	FieldNames []string `json:"field_names"`
	Values     []Value  `json:"values"`
}

// StatResult is the explicit host helper for `os.stat_result`-compatible values.
type StatResult struct {
	Mode  int64
	Ino   int64
	Dev   int64
	Nlink int64
	UID   int64
	GID   int64
	Size  int64
	Atime float64
	Mtime float64
	Ctime float64
}

// Path is an explicit Monty path value.
type Path string

// Type is a Python type object returned by Monty. Instance is true for a
// sandbox-defined class; those values are output-only.
type Type struct {
	Name     string `json:"name"`
	Instance bool   `json:"instance,omitempty"`
}

// BuiltinFunction identifies an interpreter-native Python builtin.
type BuiltinFunction struct {
	Name string `json:"name"`
}

// FileHandle is Monty's serializable virtual file state. It never contains a
// host file descriptor or host path.
type FileHandle struct {
	Path     Path   `json:"path"`
	Mode     string `json:"mode"`
	Position uint64 `json:"position"`
}

// Cycle identifies a repeated object within one converted result. ID is
// opaque and meaningful only for equality inside that result.
type Cycle struct {
	ID          uint64 `json:"id"`
	Placeholder string `json:"placeholder"`
}

// Function is the explicit external-function value used during name lookup.
type Function struct {
	Name      string  `json:"name"`
	Docstring *string `json:"docstring,omitempty"`
	Async     bool    `json:"async,omitempty"`
}

// Dataclass is the legacy host-side dataclass input. Protocol 9 exposes it
// as a host instance. Frozen and FieldNames remain available to Go handlers,
// while Monty uses the object's UUID for comparison. Read results with Instance.
//
// Methods are host-only metadata and are intentionally omitted from the wire
// format so Rust never stores Go function pointers or opaque Go values.
type Dataclass struct {
	Name       string                   `json:"name"`
	TypeID     uint64                   `json:"type_id"`
	FieldNames []string                 `json:"field_names"`
	Attrs      Dict                     `json:"attrs"`
	Frozen     bool                     `json:"frozen"`
	Methods    map[string]MethodHandler `json:"-"`
	ID         string                   `json:"id,omitempty"`
}

// Exception is both a first-class Monty value and the explicit exception shape
// returned by host callbacks.
type Exception struct {
	Type string  `json:"exc_type"`
	Arg  *string `json:"arg,omitempty"`
}

// Call describes an external function or method invocation from Monty.
type Call struct {
	FunctionName string
	Args         []Value
	Kwargs       Dict
	CallID       uint32
	IsMethodCall bool
	ObjectID     string
	Position     SourceRange
}

// OSFunction names a host OS callback that Monty requested.
type OSFunction string

const (
	OSPathExists          OSFunction = "Path.exists"
	OSPathIsFile          OSFunction = "Path.is_file"
	OSPathIsDir           OSFunction = "Path.is_dir"
	OSPathIsSymlink       OSFunction = "Path.is_symlink"
	OSPathReadText        OSFunction = "Path.read_text"
	OSPathReadBytes       OSFunction = "Path.read_bytes"
	OSPathWriteText       OSFunction = "Path.write_text"
	OSPathAppendText      OSFunction = "Path.append_text"
	OSPathWriteBytes      OSFunction = "Path.write_bytes"
	OSPathAppendBytes     OSFunction = "Path.append_bytes"
	OSPathMkdir           OSFunction = "Path.mkdir"
	OSPathUnlink          OSFunction = "Path.unlink"
	OSPathRmdir           OSFunction = "Path.rmdir"
	OSPathIterdir         OSFunction = "Path.iterdir"
	OSPathStat            OSFunction = "Path.stat"
	OSPathRename          OSFunction = "Path.rename"
	OSPathResolve         OSFunction = "Path.resolve"
	OSPathAbsolute        OSFunction = "Path.absolute"
	OSGetenv              OSFunction = "os.getenv"
	OSGetEnviron          OSFunction = "os.environ"
	OSOpen                OSFunction = "open"
	OSPathWriteBytesAt    OSFunction = "Path.write_bytes_at"
	OSPathCreateExclusive OSFunction = "Path.create_exclusive"
	OSPathScan            OSFunction = "Path.scan"
	OSImport              OSFunction = "import"
	OSImportStubs         OSFunction = "import_stubs"
	OSGetTypeHints        OSFunction = "typing.get_type_hints"
	OSUrandom             OSFunction = "os.urandom"
	OSTime                OSFunction = "time.time"
	OSSystemSleep         OSFunction = "system.sleep"
	OSAsyncSystemSleep    OSFunction = "system.async_sleep"
	OSDateToday           OSFunction = "date.today"
	OSDateTimeNow         OSFunction = "datetime.now"
)

// OSCall describes an OS-level callback requested by Monty.
type OSCall struct {
	Function OSFunction
	Args     []Value
	Kwargs   Dict
	CallID   uint32
	Position SourceRange
}

// Waiter represents a pending external result that will be resolved later.
type Waiter interface {
	Wait(context.Context) Result
}

// ExternalFunction handles a host external function callback.
type ExternalFunction func(context.Context, Call) (Result, error)

// NameLookup identifies an unresolved global or a lazy host attribute.
// ObjectID is empty for a global and identifies the receiver for an attribute.
type NameLookup struct {
	VariableName string
	ObjectID     string
	Position     SourceRange
}

// LookupHandler resolves names after registered global functions. Return a
// value with Return, an exception with Raise, or NotHandled for a missing name.
// Lookups are synchronous. A Go error becomes a Python exception.
type LookupHandler func(context.Context, NameLookup) (Result, error)

// MethodHandler handles a host class or instance method callback.
type MethodHandler = ExternalFunction

// OSHandler handles a host OS callback.
type OSHandler func(context.Context, OSCall) (Result, error)

// PrintCallback receives aggregated stdout text emitted during each execution step.
type PrintCallback func(stream string, text string)

// WriterPrintCallback writes captured stdout to an io.Writer.
func WriterPrintCallback(w io.Writer) PrintCallback {
	return func(_ string, text string) {
		_, _ = io.WriteString(w, text)
	}
}

type resultKind uint8

const (
	resultKindReturn resultKind = iota
	resultKindException
	resultKindPending
	resultKindNotHandled
	resultKindNotFound
	resultKindModuleFile
)

// Result is the explicit host callback result union.
//
// The zero value is treated as `Return(None())`, which keeps simple handlers
// ergonomic while preserving an explicit pending/exception path.
type Result struct {
	kind       resultKind
	value      Value
	exception  *Exception
	waiter     Waiter
	moduleFile *ModuleFile
}

// ModuleFile provides source for a virtual Python module or package.
// Path is the virtual filename Monty will use for __file__ and tracebacks.
type ModuleFile struct {
	Path   string `msgpack:"path"`
	Source string `msgpack:"source"`
}

// ReturnModuleFile answers an import with .py source, or a type checker's
// file search with .pyi or .py source. The host chooses which files to serve.
func ReturnModuleFile(file ModuleFile) Result {
	return Result{kind: resultKindModuleFile, moduleFile: &file}
}

// ModuleFile returns the file supplied by ReturnModuleFile, if present.
func (r Result) ModuleFile() (*ModuleFile, bool) {
	return r.moduleFile, r.kind == resultKindModuleFile
}

// Return constructs a successful callback result.
func Return(value Value) Result {
	return Result{
		kind:  resultKindReturn,
		value: value,
	}
}

// Raise constructs a callback result that raises an explicit exception.
func Raise(exception Exception) Result {
	return Result{
		kind:      resultKindException,
		exception: &exception,
	}
}

// NotHandled declines an OS request or reports an undefined name to Monty.
// Only OS and lookup handlers may decline a request.
func NotHandled() Result { return Result{kind: resultKindNotHandled} }

// IsNotHandled reports whether a handler declined the request.
func (r Result) IsNotHandled() bool { return r.kind == resultKindNotHandled }

// Pending constructs a callback result backed by a waiter.
func Pending(waiter Waiter) Result {
	return Result{
		kind:   resultKindPending,
		waiter: waiter,
	}
}

// ResourceLimits controls Monty execution limits.
//
// A zero field value uses Monty's default.
type ResourceLimits struct {
	// MaxAllocations is retained for source compatibility. Monty no
	// longer exposes an allocation-count limit, so this field is not enforced.
	// Deprecated: use MaxMemory and MaxDuration.
	MaxAllocations int
	// MaxDuration bounds execution of one feed across all its turns.
	// It excludes time suspended in host callbacks and system sleeps.
	MaxDuration time.Duration
	// MaxTurnDuration bounds execution between host callbacks.
	MaxTurnDuration time.Duration
	// MaxTotalSleep bounds cumulative system sleep for the session.
	MaxTotalSleep time.Duration
	// MaxSuspensions bounds host round trips. Zero uses Monty's default.
	MaxSuspensions    int
	MaxMemory         int
	GCInterval        int
	MaxRecursionDepth int
}

// AssertMessageAnnotations is Monty's per-operand UTF-8 byte cap for enhanced
// assertion messages. A value of zero disables annotations and restores
// CPython's empty message for a bare failing assert.
//
// CompileOptions and ReplOptions use a pointer so nil retains Monty's default
// (currently 120 bytes), while a pointer to zero explicitly disables the
// feature.
type AssertMessageAnnotations uint32

// CompileOptions configures runner compilation.
type CompileOptions struct {
	ScriptName string
	Inputs     []string
	// TimeZone is the IANA name for local time conversions. Empty means UTC.
	TimeZone string
	// UseSystemClock reads the worker clock instead of calling the OS handler.
	UseSystemClock bool
	TypeCheck      bool
	TypeCheckStubs string
	// TypeCheckFormat selects full (default), concise, azure, json, jsonlines,
	// rdjson, pylint, gitlab or github before Monty renders diagnostics.
	TypeCheckFormat          string
	TypeCheckColor           bool
	AssertMessageAnnotations *AssertMessageAnnotations
}

// StartOptions configures low-level runner execution.
type StartOptions struct {
	// WorkingDirectory is an absolute virtual path. Empty starts at /.
	WorkingDirectory string
	Inputs           map[string]Value
	Limits           *ResourceLimits
}

// ReplOptions configures REPL construction.
type ReplOptions struct {
	ScriptName string
	Limits     *ResourceLimits
	// TimeZone is the IANA name for local time conversions. Empty means UTC.
	TimeZone string
	// UseSystemClock reads the worker clock instead of calling the OS handler.
	UseSystemClock bool
	TypeCheck      bool
	TypeCheckStubs string
	// TypeCheckFormat selects full (default), concise, azure, json, jsonlines,
	// rdjson, pylint, gitlab or github before Monty renders diagnostics.
	TypeCheckFormat          string
	TypeCheckColor           bool
	AssertMessageAnnotations *AssertMessageAnnotations
}

// FeedStartOptions configures low-level REPL snippet execution.
type FeedStartOptions struct {
	// WorkingDirectory changes the virtual directory. Empty preserves it.
	WorkingDirectory string
	Inputs           map[string]Value
	SkipTypeCheck    bool
}

// RunOptions configures the high-level runner helper loop.
type RunOptions struct {
	// WorkingDirectory is an absolute virtual path. Empty starts at /.
	WorkingDirectory string
	Inputs           map[string]Value
	Functions        map[string]ExternalFunction
	Lookup           LookupHandler
	OS               OSHandler
	Print            PrintCallback
	Limits           *ResourceLimits
}

// FeedOptions configures the high-level REPL helper loop.
type FeedOptions struct {
	// WorkingDirectory changes the virtual directory. Empty preserves it.
	WorkingDirectory string
	Inputs           map[string]Value
	Functions        map[string]ExternalFunction
	Lookup           LookupHandler
	OS               OSHandler
	Print            PrintCallback
	SkipTypeCheck    bool
}

// None returns the Python None value.
func None() Value {
	return Value{}
}

// Ellipsis returns the Python Ellipsis value.
func Ellipsis() Value {
	return Value{kind: valueKindEllipsis}
}

// Bool returns a bool value.
func Bool(value bool) Value {
	return Value{kind: valueKindBool, data: value}
}

// Int returns a signed integer value.
func Int(value int64) Value {
	return Value{kind: valueKindInt, data: value}
}

// BigInt returns an arbitrary-precision integer value.
func BigInt(value *big.Int) Value {
	if value == nil {
		return Value{kind: valueKindBigInt, data: big.NewInt(0)}
	}
	return Value{kind: valueKindBigInt, data: new(big.Int).Set(value)}
}

// Float returns a float value.
func Float(value float64) Value {
	return Value{kind: valueKindFloat, data: value}
}

// String returns a string value.
func String(value string) Value {
	return Value{kind: valueKindString, data: value}
}

// Bytes returns a bytes value.
func Bytes(value []byte) Value {
	return aggregate(valueKindBytes, slices.Clone(value))
}

// List returns a list value.
func List(items ...Value) Value {
	return aggregate(valueKindList, slices.Clone(items))
}

// TupleValue returns a tuple value.
func TupleValue(items ...Value) Value {
	return aggregate(valueKindTuple, Tuple(slices.Clone(items)))
}

// NamedTupleValue returns a named-tuple value.
func NamedTupleValue(value NamedTuple) Value {
	value.FieldNames = slices.Clone(value.FieldNames)
	value.Values = slices.Clone(value.Values)
	return aggregate(valueKindNamedTuple, value)
}

// DictValue returns a dict value.
func DictValue(items Dict) Value {
	return aggregate(valueKindDict, slices.Clone(items))
}

// SetValue returns a set value.
func SetValue(items Set) Value {
	return aggregate(valueKindSet, slices.Clone(items))
}

// FrozenSetValue returns a frozenset value.
func FrozenSetValue(items FrozenSet) Value {
	return aggregate(valueKindFrozenSet, slices.Clone(items))
}

// ExceptionValue returns an exception value.
func ExceptionValue(exception Exception) Value {
	return Value{kind: valueKindException, data: exception}
}

// PathValue returns a path value.
func PathValue(path Path) Value {
	return Value{kind: valueKindPath, data: path}
}

// DataclassValue returns a dataclass value.
func DataclassValue(value Dataclass) Value {
	if value.ID == "" {
		value.ID = objectID()
	}
	value.FieldNames = slices.Clone(value.FieldNames)
	value.Attrs = slices.Clone(value.Attrs)
	return aggregate(valueKindDataclass, value)
}

// FunctionValue returns an external-function value.
func FunctionValue(function Function) Value {
	return Value{kind: valueKindFunction, data: function}
}

// ReprValue returns an output-only repr placeholder.
func ReprValue(value string) Value {
	return Value{kind: valueKindRepr, data: value}
}

// CycleValue returns an output-only cycle placeholder.
func CycleValue(value string) Value {
	return CycleRefValue(Cycle{Placeholder: value})
}

// CycleRefValue returns an output-only cycle reference with its opaque identity.
func CycleRefValue(value Cycle) Value {
	return Value{kind: valueKindCycle, data: value}
}

// DateValue returns a date value.
func DateValue(date Date) Value {
	return Value{kind: valueKindDate, data: date}
}

// DateTimeValue returns a datetime value.
func DateTimeValue(dt DateTime) Value {
	return Value{kind: valueKindDateTime, data: dt}
}

// TimeDeltaValue returns a timedelta value.
func TimeDeltaValue(td TimeDelta) Value {
	return Value{kind: valueKindTimeDelta, data: td}
}

// TimeZoneValue returns a timezone value.
func TimeZoneValue(tz TimeZone) Value {
	return Value{kind: valueKindTimeZone, data: tz}
}

// TypeValue returns a Python type object. Sandbox-defined instance types are
// output-only and will be rejected if supplied back as interpreter input.
func TypeValue(value Type) Value {
	return Value{kind: valueKindType, data: value}
}

// BuiltinFunctionValue returns an interpreter-native builtin function value.
func BuiltinFunctionValue(value BuiltinFunction) Value {
	return Value{kind: valueKindBuiltin, data: value}
}

// FileHandleValue returns serializable virtual file state.
func FileHandleValue(value FileHandle) Value {
	return Value{kind: valueKindFileHandle, data: value}
}

// Kind reports the value variant.
func (v Value) Kind() ValueKind {
	if v.kind == "" {
		return valueKindNone
	}
	return v.kind
}

// Raw exposes the underlying variant payload.
func (v Value) Raw() any {
	return v.data
}

// Dataclass returns the dataclass payload if present.
func (v Value) Dataclass() (Dataclass, bool) {
	value, ok := v.data.(Dataclass)
	return value, ok
}

// StatResult returns a stat-result payload when the value is a compatible named tuple.
func (v Value) StatResult() (StatResult, bool) {
	if v.Kind() != valueKindNamedTuple {
		return StatResult{}, false
	}
	namedTuple := v.data.(NamedTuple)
	if namedTuple.TypeName != "StatResult" || len(namedTuple.Values) != 10 {
		return StatResult{}, false
	}
	intValue := func(index int) (int64, bool) {
		value := namedTuple.Values[index]
		if value.Kind() != valueKindInt {
			return 0, false
		}
		return value.data.(int64), true
	}
	floatValue := func(index int) (float64, bool) {
		value := namedTuple.Values[index]
		if value.Kind() != valueKindFloat {
			return 0, false
		}
		return value.data.(float64), true
	}

	mode, ok := intValue(0)
	if !ok {
		return StatResult{}, false
	}
	ino, ok := intValue(1)
	if !ok {
		return StatResult{}, false
	}
	dev, ok := intValue(2)
	if !ok {
		return StatResult{}, false
	}
	nlink, ok := intValue(3)
	if !ok {
		return StatResult{}, false
	}
	uid, ok := intValue(4)
	if !ok {
		return StatResult{}, false
	}
	gid, ok := intValue(5)
	if !ok {
		return StatResult{}, false
	}
	size, ok := intValue(6)
	if !ok {
		return StatResult{}, false
	}
	atime, ok := floatValue(7)
	if !ok {
		return StatResult{}, false
	}
	mtime, ok := floatValue(8)
	if !ok {
		return StatResult{}, false
	}
	ctime, ok := floatValue(9)
	if !ok {
		return StatResult{}, false
	}

	return StatResult{
		Mode:  mode,
		Ino:   ino,
		Dev:   dev,
		Nlink: nlink,
		UID:   uid,
		GID:   gid,
		Size:  size,
		Atime: atime,
		Mtime: mtime,
		Ctime: ctime,
	}, true
}

// Function returns the function payload if present.
func (v Value) Function() (Function, bool) {
	value, ok := v.data.(Function)
	return value, ok
}

// Exception returns the exception payload if present.
func (v Value) Exception() (Exception, bool) {
	value, ok := v.data.(Exception)
	return value, ok
}

// Date returns the date payload if present.
func (v Value) Date() (Date, bool) {
	value, ok := v.data.(Date)
	return value, ok
}

// DateTime returns the datetime payload if present.
func (v Value) DateTime() (DateTime, bool) {
	value, ok := v.data.(DateTime)
	return value, ok
}

// TimeDelta returns the timedelta payload if present.
func (v Value) TimeDelta() (TimeDelta, bool) {
	value, ok := v.data.(TimeDelta)
	return value, ok
}

// TimeZone returns the timezone payload if present.
func (v Value) TimeZone() (TimeZone, bool) {
	value, ok := v.data.(TimeZone)
	return value, ok
}

// Type returns the Python type payload if present.
func (v Value) Type() (Type, bool) {
	value, ok := v.data.(Type)
	return value, ok
}

// BuiltinFunction returns the builtin-function payload if present.
func (v Value) BuiltinFunction() (BuiltinFunction, bool) {
	value, ok := v.data.(BuiltinFunction)
	return value, ok
}

// FileHandle returns the virtual file payload if present.
func (v Value) FileHandle() (FileHandle, bool) {
	value, ok := v.data.(FileHandle)
	return value, ok
}

// Cycle returns the cycle-reference payload if present.
func (v Value) Cycle() (Cycle, bool) {
	value, ok := v.data.(Cycle)
	return value, ok
}

// ValueOf converts a supported Go value into a Monty Value.
func ValueOf(value any) (Value, error) {
	switch value := value.(type) {
	case nil:
		return None(), nil
	case Value:
		return value, nil
	case bool:
		return Bool(value), nil
	case int:
		return Int(int64(value)), nil
	case int8:
		return Int(int64(value)), nil
	case int16:
		return Int(int64(value)), nil
	case int32:
		return Int(int64(value)), nil
	case int64:
		return Int(value), nil
	case uint:
		if uint64(value) <= math.MaxInt64 {
			return Int(int64(value)), nil
		}
		bigValue := new(big.Int)
		bigValue.SetUint64(uint64(value))
		return BigInt(bigValue), nil
	case uint8:
		return Int(int64(value)), nil
	case uint16:
		return Int(int64(value)), nil
	case uint32:
		return Int(int64(value)), nil
	case uint64:
		if value <= math.MaxInt64 {
			return Int(int64(value)), nil
		}
		bigValue := new(big.Int)
		bigValue.SetUint64(value)
		return BigInt(bigValue), nil
	case complex64:
		return Complex(complex128(value)), nil
	case complex128:
		return Complex(value), nil
	case Time:
		return TimeValue(value), nil
	case Decimal:
		return DecimalValue(value), nil
	case Class:
		return ClassValue(value), nil
	case Instance:
		return InstanceValue(value), nil
	case Module:
		return ModuleValue(value), nil
	case float32:
		return Float(float64(value)), nil
	case float64:
		return Float(value), nil
	case string:
		return String(value), nil
	case []byte:
		return Bytes(value), nil
	case []Value:
		return List(value...), nil
	case []any:
		items := make([]Value, 0, len(value))
		for _, item := range value {
			converted, err := ValueOf(item)
			if err != nil {
				return Value{}, err
			}
			items = append(items, converted)
		}
		return List(items...), nil
	case Tuple:
		return aggregate(valueKindTuple, value), nil
	case NamedTuple:
		return NamedTupleValue(value), nil
	case Dict:
		return DictValue(value), nil
	case Set:
		return SetValue(value), nil
	case FrozenSet:
		return FrozenSetValue(value), nil
	case Path:
		return PathValue(value), nil
	case Dataclass:
		return DataclassValue(value), nil
	case Function:
		return FunctionValue(value), nil
	case Exception:
		return ExceptionValue(value), nil
	case Date:
		return DateValue(value), nil
	case DateTime:
		return DateTimeValue(value), nil
	case TimeDelta:
		return TimeDeltaValue(value), nil
	case TimeZone:
		return TimeZoneValue(value), nil
	case Type:
		return TypeValue(value), nil
	case BuiltinFunction:
		return BuiltinFunctionValue(value), nil
	case FileHandle:
		return FileHandleValue(value), nil
	case *big.Int:
		return BigInt(value), nil
	case big.Int:
		return BigInt(&value), nil
	case map[string]Value:
		items := make(Dict, 0, len(value))
		for key, item := range value {
			items = append(items, Pair{Key: String(key), Value: item})
		}
		return DictValue(items), nil
	case StatResult:
		return NamedTupleValue(value.namedTuple()), nil
	case map[string]any:
		items := make(Dict, 0, len(value))
		for key, item := range value {
			converted, err := ValueOf(item)
			if err != nil {
				return Value{}, err
			}
			items = append(items, Pair{Key: String(key), Value: converted})
		}
		return DictValue(items), nil
	default:
		return Value{}, fmt.Errorf("unsupported Monty value type %T", value)
	}
}

// MustValueOf converts a Go value and panics if conversion fails.
func MustValueOf(value any) Value {
	converted, err := ValueOf(value)
	if err != nil {
		panic(err)
	}
	return converted
}

// Error formats the exception as `Type: message`.
func (e Exception) Error() string {
	if e.Arg == nil || *e.Arg == "" {
		return e.Type
	}
	return e.Type + ": " + *e.Arg
}

// FromError converts an arbitrary Go error into an explicit exception shape.
func (e Exception) FromError(err error) Exception {
	return exceptionFromError(err)
}

func exceptionFromError(err error) Exception {
	if err == nil {
		return Exception{Type: "RuntimeError"}
	}
	var explicit Exception
	if errors.As(err, &explicit) {
		return explicit
	}
	type causer interface {
		Unwrap() error
	}
	if wrapped, ok := err.(causer); ok && wrapped.Unwrap() != nil {
		var nested Exception
		if errors.As(wrapped.Unwrap(), &nested) {
			return nested
		}
	}
	message := err.Error()
	return Exception{
		Type: "RuntimeError",
		Arg:  &message,
	}
}

func (r Result) wireValue() Value {
	if r.kind == resultKindReturn {
		return r.value
	}
	return None()
}

// Value returns the success value for a return result.
func (r Result) Value() Value {
	return r.wireValue()
}

func (r Result) wireException() *Exception {
	if r.kind == resultKindException {
		return r.exception
	}
	return nil
}

// Raised returns the explicit exception payload for an exception result.
func (r Result) Raised() (*Exception, bool) {
	exception := r.wireException()
	return exception, exception != nil
}

func (r Result) wirePending() bool {
	return r.kind == resultKindPending
}

// IsPending reports whether the result is pending.
func (r Result) IsPending() bool {
	return r.wirePending()
}

func (r Result) waiterValue() Waiter {
	return r.waiter
}

// Waiter returns the waiter attached to a pending result.
func (r Result) Waiter() Waiter {
	return r.waiterValue()
}

func (v Value) MarshalJSON() ([]byte, error) {
	switch v.Kind() {
	case valueKindNone:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
		}{Kind: valueKindNone})
	case valueKindEllipsis:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
		}{Kind: valueKindEllipsis})
	case valueKindBool:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value bool      `json:"value"`
		}{Kind: valueKindBool, Value: v.data.(bool)})
	case valueKindInt:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value int64     `json:"value"`
		}{Kind: valueKindInt, Value: v.data.(int64)})
	case valueKindBigInt:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value string    `json:"value"`
		}{Kind: valueKindBigInt, Value: v.data.(*big.Int).String()})
	case valueKindFloat:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value float64   `json:"value"`
		}{Kind: valueKindFloat, Value: v.data.(float64)})
	case valueKindString:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value string    `json:"value"`
		}{Kind: valueKindString, Value: v.data.(string)})
	case valueKindBytes:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value []byte    `json:"value"`
		}{Kind: valueKindBytes, Value: v.data.([]byte)})
	case valueKindList:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Items []Value   `json:"items"`
		}{Kind: valueKindList, Items: v.data.([]Value)})
	case valueKindTuple:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Items Tuple     `json:"items"`
		}{Kind: valueKindTuple, Items: v.data.(Tuple)})
	case valueKindNamedTuple:
		payload := v.data.(NamedTuple)
		return json.Marshal(struct {
			Kind       ValueKind `json:"kind"`
			TypeName   string    `json:"type_name"`
			FieldNames []string  `json:"field_names"`
			Values     []Value   `json:"values"`
		}{
			Kind:       valueKindNamedTuple,
			TypeName:   payload.TypeName,
			FieldNames: payload.FieldNames,
			Values:     payload.Values,
		})
	case valueKindDict:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Items Dict      `json:"items"`
		}{Kind: valueKindDict, Items: v.data.(Dict)})
	case valueKindSet:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Items Set       `json:"items"`
		}{Kind: valueKindSet, Items: v.data.(Set)})
	case valueKindFrozenSet:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Items FrozenSet `json:"items"`
		}{Kind: valueKindFrozenSet, Items: v.data.(FrozenSet)})
	case valueKindException:
		payload := v.data.(Exception)
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Type string    `json:"exc_type"`
			Arg  *string   `json:"arg,omitempty"`
		}{
			Kind: valueKindException,
			Type: payload.Type,
			Arg:  payload.Arg,
		})
	case valueKindPath:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value string    `json:"value"`
		}{Kind: valueKindPath, Value: string(v.data.(Path))})
	case valueKindNotImplemented:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
		}{v.Kind()})
	case valueKindComplex:
		n := v.data.(complex128)
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Real float64   `json:"real"`
			Imag float64   `json:"imag"`
		}{v.Kind(), real(n), imag(n)})
	case valueKindDecimal:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value Decimal   `json:"value"`
		}{v.Kind(), v.data.(Decimal)})
	case valueKindTime:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Time
		}{v.Kind(), v.data.(Time)})
	case valueKindClass:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Class
		}{v.Kind(), v.data.(Class)})
	case valueKindInstance:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Instance
		}{v.Kind(), v.data.(Instance)})
	case valueKindModule:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Module
		}{v.Kind(), v.data.(Module)})
	case valueKindDataclass:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Dataclass
		}{v.Kind(), v.data.(Dataclass)})
	case valueKindFunction:
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Function
		}{v.Kind(), v.data.(Function)})
	case valueKindRepr:
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Value string    `json:"value"`
		}{Kind: valueKindRepr, Value: v.data.(string)})
	case valueKindCycle:
		payload := v.data.(Cycle)
		return json.Marshal(struct {
			Kind        ValueKind `json:"kind"`
			ID          uint64    `json:"id"`
			Placeholder string    `json:"placeholder"`
		}{Kind: valueKindCycle, ID: payload.ID, Placeholder: payload.Placeholder})
	case valueKindDate:
		payload := v.data.(Date)
		return json.Marshal(struct {
			Kind  ValueKind `json:"kind"`
			Year  int32     `json:"year"`
			Month uint8     `json:"month"`
			Day   uint8     `json:"day"`
		}{Kind: valueKindDate, Year: payload.Year, Month: payload.Month, Day: payload.Day})
	case valueKindDateTime:
		payload := v.data.(DateTime)
		return json.Marshal(struct {
			Kind          ValueKind `json:"kind"`
			Year          int32     `json:"year"`
			Month         uint8     `json:"month"`
			Day           uint8     `json:"day"`
			Hour          uint8     `json:"hour"`
			Minute        uint8     `json:"minute"`
			Second        uint8     `json:"second"`
			Microsecond   uint32    `json:"microsecond"`
			OffsetSeconds *int32    `json:"offset_seconds,omitempty"`
			TimezoneName  *string   `json:"timezone_name,omitempty"`
		}{
			Kind: valueKindDateTime, Year: payload.Year, Month: payload.Month,
			Day: payload.Day, Hour: payload.Hour, Minute: payload.Minute,
			Second: payload.Second, Microsecond: payload.Microsecond,
			OffsetSeconds: payload.OffsetSeconds, TimezoneName: payload.TimezoneName,
		})
	case valueKindTimeDelta:
		payload := v.data.(TimeDelta)
		return json.Marshal(struct {
			Kind         ValueKind `json:"kind"`
			Days         int32     `json:"days"`
			Seconds      int32     `json:"seconds"`
			Microseconds int32     `json:"microseconds"`
		}{Kind: valueKindTimeDelta, Days: payload.Days, Seconds: payload.Seconds, Microseconds: payload.Microseconds})
	case valueKindTimeZone:
		payload := v.data.(TimeZone)
		return json.Marshal(struct {
			Kind          ValueKind `json:"kind"`
			OffsetSeconds int32     `json:"offset_seconds"`
			Name          *string   `json:"name,omitempty"`
		}{Kind: valueKindTimeZone, OffsetSeconds: payload.OffsetSeconds, Name: payload.Name})
	case valueKindType:
		payload := v.data.(Type)
		return json.Marshal(struct {
			Kind     ValueKind `json:"kind"`
			Name     string    `json:"name"`
			Instance bool      `json:"instance,omitempty"`
		}{Kind: valueKindType, Name: payload.Name, Instance: payload.Instance})
	case valueKindBuiltin:
		payload := v.data.(BuiltinFunction)
		return json.Marshal(struct {
			Kind ValueKind `json:"kind"`
			Name string    `json:"name"`
		}{Kind: valueKindBuiltin, Name: payload.Name})
	case valueKindFileHandle:
		payload := v.data.(FileHandle)
		return json.Marshal(struct {
			Kind     ValueKind `json:"kind"`
			Path     Path      `json:"path"`
			Mode     string    `json:"mode"`
			Position uint64    `json:"position"`
		}{Kind: valueKindFileHandle, Path: payload.Path, Mode: payload.Mode, Position: payload.Position})
	default:
		return nil, fmt.Errorf("unsupported value kind %q", v.kind)
	}
}

// UnmarshalJSON decodes the stable Rust/Go wire schema for values.
func (v *Value) UnmarshalJSON(data []byte) error {
	var envelope struct {
		Kind ValueKind `json:"kind"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}

	switch envelope.Kind {
	case valueKindNone:
		*v = None()
	case valueKindEllipsis:
		*v = Ellipsis()
	case valueKindNotImplemented:
		*v = NotImplemented()
	case valueKindComplex:
		var payload struct {
			Real float64 `json:"real"`
			Imag float64 `json:"imag"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = Complex(complex(payload.Real, payload.Imag))
	case valueKindDecimal:
		var payload struct {
			Value Decimal `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = DecimalValue(payload.Value)
	case valueKindTime:
		var payload Time
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = TimeValue(payload)
	case valueKindClass:
		var payload Class
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = ClassValue(payload)
	case valueKindInstance:
		var payload Instance
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = InstanceValue(payload)
	case valueKindModule:
		var payload Module
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = ModuleValue(payload)

	case valueKindBool:
		var payload struct {
			Value bool `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = Bool(payload.Value)
	case valueKindInt:
		var payload struct {
			Value int64 `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = Int(payload.Value)
	case valueKindBigInt:
		var payload struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		bigValue, ok := new(big.Int).SetString(payload.Value, 10)
		if !ok {
			return fmt.Errorf("invalid bigint %q", payload.Value)
		}
		*v = BigInt(bigValue)
	case valueKindFloat:
		var payload struct {
			Value float64 `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = Float(payload.Value)
	case valueKindString:
		var payload struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = String(payload.Value)
	case valueKindBytes:
		var payload struct {
			Value []byte `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = Bytes(payload.Value)
	case valueKindList:
		var payload struct {
			Items []Value `json:"items"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = List(payload.Items...)
	case valueKindTuple:
		var payload struct {
			Items Tuple `json:"items"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = TupleValue(payload.Items...)
	case valueKindNamedTuple:
		var payload NamedTuple
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = NamedTupleValue(payload)
	case valueKindDict:
		var payload struct {
			Items Dict `json:"items"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = DictValue(payload.Items)
	case valueKindSet:
		var payload struct {
			Items Set `json:"items"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = SetValue(payload.Items)
	case valueKindFrozenSet:
		var payload struct {
			Items FrozenSet `json:"items"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = FrozenSetValue(payload.Items)
	case valueKindException:
		var payload struct {
			Type string  `json:"exc_type"`
			Arg  *string `json:"arg"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = ExceptionValue(Exception{Type: payload.Type, Arg: payload.Arg})
	case valueKindPath:
		var payload struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = PathValue(Path(payload.Value))
	case valueKindDataclass:
		var payload Dataclass
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = DataclassValue(payload)
	case valueKindFunction:
		var payload Function
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = FunctionValue(payload)
	case valueKindRepr:
		var payload struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = ReprValue(payload.Value)
	case valueKindCycle:
		var payload struct {
			ID          uint64 `json:"id"`
			Placeholder string `json:"placeholder"`
		}
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = CycleRefValue(Cycle{ID: payload.ID, Placeholder: payload.Placeholder})
	case valueKindDate:
		var payload Date
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = DateValue(payload)
	case valueKindDateTime:
		var payload DateTime
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = DateTimeValue(payload)
	case valueKindTimeDelta:
		var payload TimeDelta
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = TimeDeltaValue(payload)
	case valueKindTimeZone:
		var payload TimeZone
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = TimeZoneValue(payload)
	case valueKindType:
		var payload Type
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = TypeValue(payload)
	case valueKindBuiltin:
		var payload BuiltinFunction
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = BuiltinFunctionValue(payload)
	case valueKindFileHandle:
		var payload FileHandle
		if err := json.Unmarshal(data, &payload); err != nil {
			return err
		}
		*v = FileHandleValue(payload)
	default:
		return fmt.Errorf("unknown value kind %q", envelope.Kind)
	}
	return nil
}

func (v Value) String() string {
	switch v.Kind() {
	case valueKindNone:
		return "None"
	case valueKindEllipsis:
		return "Ellipsis"
	case valueKindNotImplemented:
		return "NotImplemented"
	case valueKindComplex:
		return strings.Replace(fmt.Sprint(v.data), "i)", "j)", 1)
	case valueKindDecimal:
		return string(v.data.(Decimal))
	case valueKindClass:
		return "<class '" + v.data.(Class).Name + "'>"
	case valueKindInstance:
		return "<" + v.data.(Instance).Class.Name + " object>"
	case valueKindModule:
		return "<module '" + v.data.(Module).Name + "'>"
	case valueKindTime:
		t := v.data.(Time)
		return formatClock(t.Hour, t.Minute, t.Second, t.Microsecond, t.OffsetSeconds)
	case valueKindBool, valueKindInt, valueKindFloat, valueKindString:
		return fmt.Sprintf("%v", v.data)
	case valueKindBigInt:
		return v.data.(*big.Int).String()
	case valueKindBytes:
		return fmt.Sprintf("%q", v.data.([]byte))
	case valueKindPath:
		return string(v.data.(Path))
	case valueKindException:
		return v.data.(Exception).Error()
	case valueKindFunction:
		return v.data.(Function).Name
	case valueKindType:
		return "<class '" + v.data.(Type).Name + "'>"
	case valueKindBuiltin:
		return "<built-in function " + v.data.(BuiltinFunction).Name + ">"
	case valueKindFileHandle:
		file := v.data.(FileHandle)
		return fmt.Sprintf("<file name=%q mode=%q>", file.Path, file.Mode)
	case valueKindCycle:
		return v.data.(Cycle).Placeholder
	case valueKindDate:
		d := v.data.(Date)
		return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
	case valueKindDateTime:
		dt := v.data.(DateTime)
		return fmt.Sprintf("%04d-%02d-%02d ", dt.Year, dt.Month, dt.Day) + formatClock(dt.Hour, dt.Minute, dt.Second, dt.Microsecond, dt.OffsetSeconds)
	case valueKindTimeDelta:
		td := v.data.(TimeDelta)
		return fmt.Sprintf("timedelta(days=%d, seconds=%d, microseconds=%d)", td.Days, td.Seconds, td.Microseconds)
	case valueKindTimeZone:
		tz := v.data.(TimeZone)
		if tz.Name != nil {
			return *tz.Name
		}
		offset := tz.OffsetSeconds
		sign := "+"
		if offset < 0 {
			sign = "-"
			offset = -offset
		}
		return fmt.Sprintf("UTC%s%02d:%02d", sign, offset/3600, (offset%3600)/60)
	default:
		typeName := string(v.Kind())
		typeName = strings.ReplaceAll(typeName, "_", " ")
		return typeName
	}
}

func (s StatResult) namedTuple() NamedTuple {
	return NamedTuple{
		TypeName: "StatResult",
		FieldNames: []string{
			"st_mode",
			"st_ino",
			"st_dev",
			"st_nlink",
			"st_uid",
			"st_gid",
			"st_size",
			"st_atime",
			"st_mtime",
			"st_ctime",
		},
		Values: []Value{
			Int(s.Mode),
			Int(s.Ino),
			Int(s.Dev),
			Int(s.Nlink),
			Int(s.UID),
			Int(s.GID),
			Int(s.Size),
			Float(s.Atime),
			Float(s.Mtime),
			Float(s.Ctime),
		},
	}
}

func formatClock(hour, minute, second uint8, micros uint32, offset *int32) string {
	base := fmt.Sprintf("%02d:%02d:%02d", hour, minute, second)
	if micros != 0 {
		base += fmt.Sprintf(".%06d", micros)
	}
	if offset != nil {
		seconds := int64(*offset)
		sign := "+"
		if seconds < 0 {
			sign = "-"
			seconds = -seconds
		}
		base += fmt.Sprintf("%s%02d:%02d", sign, seconds/3600, seconds%3600/60)
		if seconds%60 != 0 {
			base += fmt.Sprintf(":%02d", seconds%60)
		}
	}
	return base
}

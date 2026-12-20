package monty

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/regularkevvv/gomonty/internal/ffi"
)

var (
	// ErrClosed reports that a handle-backed object no longer owns a native handle.
	ErrClosed = errors.New("monty handle is closed")
	// ErrConcurrentUse reports that the same handle-backed object is already being used.
	ErrConcurrentUse = errors.New("monty handle is already in use")
)

// Runner is the compiled runner entrypoint for Monty code.
type Runner struct {
	state *runnerState
}

// Repl is a stateful Monty REPL session.
type Repl struct {
	state *replState
}

// Progress is the low-level pause/resume execution interface.
type Progress interface {
	isProgress()
}

// Snapshot is a paused external function, method call, or OS call.
type Snapshot struct {
	progressBase
	FunctionName string
	Args         []Value
	Kwargs       Dict
	CallID       uint32
	IsOSFunction bool
	IsMethodCall bool
	ObjectID     string
	// SystemSleep is the worker-requested, capped delay or nil for ordinary calls.
	SystemSleep *time.Duration
	// AllowEagerAwait reports whether the caller may await a result before resuming.
	AllowEagerAwait bool
}

// NameLookupSnapshot is a paused unresolved-name lookup.
type NameLookupSnapshot struct {
	progressBase
	VariableName string
	ObjectID     string
}

// FutureSnapshot is a paused future-resolution state.
type FutureSnapshot struct {
	progressBase
	pendingCallIDs []uint32
}

// Complete is a finished execution result.
type Complete struct {
	Output     Value
	ScriptName string
	IsRepl     bool
}

type runnerState struct {
	mu     sync.Mutex
	handle *ffi.Runner
}

type replState struct {
	receivers receiverRegistry
	mu        sync.Mutex
	handle    *ffi.Repl
	inFlight  bool
}

type progressState struct {
	mu     sync.Mutex
	handle *ffi.Progress
	owner  *replState
}

type progressBase struct {
	state    *progressState
	Position SourceRange
}

// Close releases the native runner handle. It is safe to call more than once.
func (r *Runner) Close() error {
	if r == nil || r.state == nil {
		return nil
	}
	if !r.state.mu.TryLock() {
		return ErrConcurrentUse
	}
	handle := r.state.handle
	r.state.handle = nil
	r.state.mu.Unlock()
	if handle != nil {
		handle.Close()
	}
	return nil
}

// Close releases an idle REPL session and returns its worker to the internal
// pool. A REPL with an in-flight feed must be abandoned through its snapshot.
func (r *Repl) Close() error {
	if r == nil || r.state == nil {
		return nil
	}
	if !r.state.mu.TryLock() {
		return ErrConcurrentUse
	}
	if r.state.inFlight {
		r.state.mu.Unlock()
		return ErrConcurrentUse
	}
	handle := r.state.handle
	r.state.handle = nil
	clear(r.state.receivers)
	r.state.mu.Unlock()
	if handle != nil {
		handle.Close()
	}
	return nil
}

// New compiles Monty code into a reusable runner.
func New(code string, opts CompileOptions) (*Runner, error) {
	payload, err := marshalWire(newWireCompileOptions(opts))
	if err != nil {
		return nil, err
	}

	result := ffi.NewRunner([]byte(code), payload)
	if result.Error != nil {
		return nil, newError(result.Error)
	}
	return &Runner{
		state: &runnerState{handle: result.Runner},
	}, nil
}

// LoadRunner restores a serialized runner.
func LoadRunner(data []byte) (*Runner, error) {
	result := ffi.LoadRunner(data)
	if result.Error != nil {
		return nil, newError(result.Error)
	}
	return &Runner{
		state: &runnerState{handle: result.Runner},
	}, nil
}

// LoadSnapshot restores a serialized non-REPL or REPL snapshot without an owner REPL.
func LoadSnapshot(data []byte) (Progress, error) {
	result := ffi.LoadProgress(data)
	if result.Error != nil {
		return nil, newError(result.Error)
	}
	return progressFromResult(result.Progress, result.ProgressPayload, nil)
}

// LoadReplSnapshot restores a serialized REPL snapshot and also returns its
// owning REPL. The REPL remains single-flight until the snapshot completes or
// is abandoned.
func LoadReplSnapshot(data []byte) (Progress, *Repl, error) {
	owner := &Repl{state: &replState{receivers: make(receiverRegistry), inFlight: true}}
	result := ffi.LoadProgress(data)
	if result.Error != nil {
		return nil, nil, newError(result.Error)
	}

	progress, err := progressFromResult(result.Progress, result.ProgressPayload, owner.state)
	if err != nil {
		return nil, nil, err
	}
	return progress, owner, nil
}

// NewRepl constructs an empty REPL session.
func NewRepl(opts ReplOptions) (*Repl, error) {
	payload, err := marshalWire(newWireReplOptions(opts))
	if err != nil {
		return nil, err
	}

	result := ffi.NewRepl(payload)
	if result.Error != nil {
		return nil, newError(result.Error)
	}
	return &Repl{
		state: &replState{receivers: make(receiverRegistry), handle: result.Repl},
	}, nil
}

// LoadRepl restores an idle REPL session previously serialized by Repl.Dump.
func LoadRepl(data []byte) (*Repl, error) {
	result := ffi.LoadRepl(data)
	if result.Error != nil {
		return nil, newError(result.Error)
	}
	return &Repl{
		state: &replState{receivers: make(receiverRegistry), handle: result.Repl},
	}, nil
}

// Dump serializes the runner.
func (r *Runner) Dump() ([]byte, error) {
	handle, release, err := r.state.borrow()
	if err != nil {
		return nil, err
	}
	defer release()

	data, ffiErr := handle.Dump()
	if ffiErr != nil {
		return nil, newError(ffiErr)
	}
	return data, nil
}

// TypeCheck runs static type checking on the compiled runner.
func (r *Runner) TypeCheck(prefix string) error {
	handle, release, err := r.state.borrow()
	if err != nil {
		return err
	}
	defer release()

	if ffiErr := handle.TypeCheck([]byte(prefix)); ffiErr != nil {
		return newError(ffiErr)
	}
	return nil
}

// Start begins low-level runner execution.
func (r *Runner) Start(ctx context.Context, opts StartOptions) (Progress, error) {
	return r.start(ctx, opts, nil, nil)
}

func (r *Runner) start(ctx context.Context, opts StartOptions, print PrintCallback, receivers receiverRegistry) (Progress, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	handle, release, err := r.state.borrow()
	if err != nil {
		return nil, err
	}
	defer release()

	wireOptions, err := newWireStartOptions(opts, receivers)
	if err != nil {
		return nil, err
	}

	payload, err := marshalWire(wireOptions)
	if err != nil {
		return nil, err
	}

	result := handle.Start(payload)
	return consumeOpResult(result, nil, print)
}

// Run executes the runner through the high-level host callback loop.
func (r *Runner) Run(ctx context.Context, opts RunOptions) (Value, error) {
	receivers := make(receiverRegistry)
	progress, err := r.start(ctx, StartOptions{
		WorkingDirectory: opts.WorkingDirectory,
		Inputs:           opts.Inputs,
		Limits:           opts.Limits,
	}, opts.Print, receivers)
	if err != nil {
		return Value{}, err
	}
	return dispatchLoop(ctx, progress, dispatchConfig{
		receivers: receivers,
		functions: opts.Functions,
		lookup:    opts.Lookup,
		os:        opts.OS,
		print:     opts.Print,
	})
}

// Dump serializes the REPL session.
func (r *Repl) Dump() ([]byte, error) {
	handle, release, err := r.state.borrow()
	if err != nil {
		return nil, err
	}
	defer release()

	data, ffiErr := handle.Dump()
	if ffiErr != nil {
		return nil, newError(ffiErr)
	}
	return data, nil
}

// WorkerPID returns the current local Monty worker process ID. It is intended
// for diagnostics and crash-isolation tests; callers must not treat it as a
// stable session identifier.
func (r *Repl) WorkerPID() (int, bool) {
	handle, release, err := r.state.borrow()
	if err != nil {
		return 0, false
	}
	defer release()

	pid := handle.WorkerPID()
	return int(pid), pid != 0
}

// FeedStart begins low-level REPL snippet execution.
func (r *Repl) FeedStart(ctx context.Context, code string, opts FeedStartOptions) (Progress, error) {
	return r.feedStart(ctx, code, opts, nil)
}

func (r *Repl) feedStart(ctx context.Context, code string, opts FeedStartOptions, print PrintCallback) (Progress, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	handle, err := r.state.takeForExecution()
	if err != nil {
		return nil, err
	}

	wireOptions, err := newWireFeedOptions(opts, r.state.receivers)
	if err != nil {
		r.state.restore(handle)
		return nil, err
	}

	payload, err := marshalWire(wireOptions)
	if err != nil {
		r.state.restore(handle)
		return nil, err
	}

	result := handle.FeedStart([]byte(code), payload)
	handle.Close()
	progress, consumeErr := consumeOpResult(result, r.state, print)
	if consumeErr != nil {
		return nil, consumeErr
	}
	return progress, nil
}

// FeedRun executes a REPL snippet through the high-level host callback loop.
func (r *Repl) FeedRun(ctx context.Context, code string, opts FeedOptions) (Value, error) {
	progress, err := r.feedStart(ctx, code, FeedStartOptions{
		WorkingDirectory: opts.WorkingDirectory,
		Inputs:           opts.Inputs,
		SkipTypeCheck:    opts.SkipTypeCheck,
	}, opts.Print)
	if err != nil {
		return Value{}, err
	}
	return dispatchLoop(ctx, progress, dispatchConfig{
		receivers: r.state.receivers,
		functions: opts.Functions,
		lookup:    opts.Lookup,
		os:        opts.OS,
		print:     opts.Print,
	})
}

// Dump serializes the current snapshot.
func (s *Snapshot) Dump() ([]byte, error) {
	return s.progressBase.dump()
}

// Dump serializes the current name-lookup snapshot.
func (s *NameLookupSnapshot) Dump() ([]byte, error) {
	return s.progressBase.dump()
}

// Dump serializes the current future snapshot.
func (s *FutureSnapshot) Dump() ([]byte, error) {
	return s.progressBase.dump()
}

// ResumeReturn resumes a function or OS snapshot with a return value.
func (s *Snapshot) ResumeReturn(ctx context.Context, value Value) (Progress, error) {
	wireResult, err := newWireCallResult(Return(value), nil)
	if err != nil {
		return nil, err
	}

	payload, err := marshalWire(wireResult)
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

// ResumeException resumes a function or OS snapshot by raising an exception.
func (s *Snapshot) ResumeException(ctx context.Context, exception Exception) (Progress, error) {
	wireResult, err := newWireCallResult(Raise(exception), nil)
	if err != nil {
		return nil, err
	}

	payload, err := marshalWire(wireResult)
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

// ResumeNotFound reports an unknown external function to Monty. The
// interpreter raises NameError at the original call site.
func (s *Snapshot) ResumeNotFound(ctx context.Context) (Progress, error) {
	if s.IsOSFunction || s.IsMethodCall {
		return nil, errors.New("only external function names can be unresolved")
	}
	payload, err := marshalWire(wireCallResult{Kind: wireCallResultNotFound})
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

// ResumeNotHandled lets the sandbox apply the OS operation's default behavior.
func (s *Snapshot) ResumeNotHandled(ctx context.Context) (Progress, error) {
	if !s.IsOSFunction {
		return nil, errors.New("only OS calls can be declined")
	}
	payload, err := marshalWire(wireCallResult{Kind: wireCallResultNotHandled})
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

// ResumeModuleFile answers an import with the contents of a virtual file.
func (s *Snapshot) ResumeModuleFile(ctx context.Context, file ModuleFile) (Progress, error) {
	if !s.acceptsModuleFile() {
		return nil, errModuleFile
	}
	payload, err := marshalWire(wireCallResult{Kind: wireCallResultModuleFile, ModuleFile: &file})
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

var errModuleFile = errors.New("a module file can only answer an import with a search path")

func (s *Snapshot) acceptsModuleFile() bool {
	if !s.IsOSFunction || len(s.Args) != 2 || (OSFunction(s.FunctionName) != OSImport && OSFunction(s.FunctionName) != OSImportStubs) {
		return false
	}
	dirs, ok := s.Args[1].Raw().([]Value)
	return ok && len(dirs) > 0
}

// ResumePending resumes a function or OS snapshot with a pending future.
func (s *Snapshot) ResumePending(ctx context.Context) (Progress, error) {
	payload, err := marshalWire(wireCallResult{Kind: wireCallResultPending})
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeCall(ctx, payload, nil)
}

// ResumeValue resumes a name lookup with a resolved value.
func (s *NameLookupSnapshot) ResumeValue(ctx context.Context, value Value) (Progress, error) {
	return s.resume(ctx, Return(value))
}

// ResumeException raises a host exception at the Python lookup site.
func (s *NameLookupSnapshot) ResumeException(ctx context.Context, exception Exception) (Progress, error) {
	return s.resume(ctx, Raise(exception))
}

// ResumeUndefined resumes a name lookup as undefined.
func (s *NameLookupSnapshot) ResumeUndefined(ctx context.Context) (Progress, error) {
	return s.resume(ctx, NotHandled())
}

func (s *NameLookupSnapshot) resume(ctx context.Context, result Result) (Progress, error) {
	payload, err := lookupPayload(result, nil)
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeLookup(ctx, payload, nil)
}

// PendingCallIDs returns the unresolved call IDs for the future snapshot.
func (s *FutureSnapshot) PendingCallIDs() []uint32 {
	return append([]uint32(nil), s.pendingCallIDs...)
}

// WorkerPID returns the local worker process ID currently owning this paused
// execution. The value is diagnostic and may change after restore/recovery.
func (s *Snapshot) WorkerPID() (int, bool) {
	return s.progressBase.workerPID()
}

// WorkerPID returns the local worker process ID currently owning this paused
// execution. The value is diagnostic and may change after restore/recovery.
func (s *NameLookupSnapshot) WorkerPID() (int, bool) {
	return s.progressBase.workerPID()
}

// WorkerPID returns the local worker process ID currently owning this paused
// execution. The value is diagnostic and may change after restore/recovery.
func (s *FutureSnapshot) WorkerPID() (int, bool) {
	return s.progressBase.workerPID()
}

// ResumeResults resumes a future snapshot with zero or more resolved call IDs.
func (s *FutureSnapshot) ResumeResults(ctx context.Context, results map[uint32]Result) (Progress, error) {
	wireResults, err := newWireFutureResults(results, nil)
	if err != nil {
		return nil, err
	}

	payload, err := marshalWire(wireResults)
	if err != nil {
		return nil, err
	}
	return s.progressBase.resumeFutures(ctx, payload, nil)
}

func (s *Snapshot) isProgress()           {}
func (s *NameLookupSnapshot) isProgress() {}
func (s *FutureSnapshot) isProgress()     {}
func (s *Complete) isProgress()           {}

func (s *Snapshot) restoreOwner() error {
	return s.progressBase.restoreOwner()
}

func (s *NameLookupSnapshot) restoreOwner() error {
	return s.progressBase.restoreOwner()
}

func (s *FutureSnapshot) restoreOwner() error {
	return s.progressBase.restoreOwner()
}

func (b *progressBase) dump() ([]byte, error) {
	handle, release, err := b.state.borrow()
	if err != nil {
		return nil, err
	}
	defer release()

	bytes, ffiErr := handle.Dump()
	if ffiErr != nil {
		return nil, newError(ffiErr)
	}
	return bytes, nil
}

func (b *progressBase) workerPID() (int, bool) {
	handle, release, err := b.state.borrow()
	if err != nil {
		return 0, false
	}
	defer release()

	pid := handle.WorkerPID()
	return int(pid), pid != 0
}

func (b *progressBase) resumeCall(ctx context.Context, payload []byte, print PrintCallback) (Progress, error) {
	if err := ctx.Err(); err != nil {
		if restoreErr := b.restoreOwner(); restoreErr != nil {
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}

	handle, owner, err := b.state.take()
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	return consumeOpResult(handle.ResumeCall(payload), owner, print)
}

func (b *progressBase) resumeLookup(ctx context.Context, payload []byte, print PrintCallback) (Progress, error) {
	if err := ctx.Err(); err != nil {
		if restoreErr := b.restoreOwner(); restoreErr != nil {
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}

	handle, owner, err := b.state.take()
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	return consumeOpResult(handle.ResumeLookup(payload), owner, print)
}

func (b *progressBase) resumeFutures(ctx context.Context, payload []byte, print PrintCallback) (Progress, error) {
	if err := ctx.Err(); err != nil {
		if restoreErr := b.restoreOwner(); restoreErr != nil {
			return nil, errors.Join(err, restoreErr)
		}
		return nil, err
	}

	handle, owner, err := b.state.take()
	if err != nil {
		return nil, err
	}
	defer handle.Close()

	return consumeOpResult(handle.ResumeFutures(payload), owner, print)
}

// Close abandons a suspended call, releases its checkout and restores the
// owning REPL to its pre-feed state. Closing a consumed snapshot is harmless.
func (b *progressBase) Close() error {
	if b == nil || b.state == nil {
		return nil
	}
	err := b.restoreOwner()
	if errors.Is(err, ErrClosed) {
		return nil
	}
	return err
}

func (b *progressBase) restoreOwner() error {
	handle, owner, err := b.state.take()
	if err != nil {
		return err
	}
	defer handle.Close()

	if owner == nil {
		return nil
	}
	result := handle.TakeRepl()
	if result.Error != nil {
		owner.clear()
		return newError(result.Error)
	}
	owner.restore(result.Repl)
	return nil
}

func (s *runnerState) borrow() (*ffi.Runner, func(), error) {
	if s == nil || !s.mu.TryLock() {
		return nil, nil, ErrConcurrentUse
	}
	if s.handle == nil {
		s.mu.Unlock()
		return nil, nil, ErrClosed
	}
	return s.handle, s.mu.Unlock, nil
}

func (s *replState) borrow() (*ffi.Repl, func(), error) {
	if s == nil || !s.mu.TryLock() {
		return nil, nil, ErrConcurrentUse
	}
	if s.handle == nil {
		inFlight := s.inFlight
		s.mu.Unlock()
		if inFlight {
			return nil, nil, ErrConcurrentUse
		}
		return nil, nil, ErrClosed
	}
	return s.handle, s.mu.Unlock, nil
}

func (s *replState) takeForExecution() (*ffi.Repl, error) {
	if s == nil || !s.mu.TryLock() {
		return nil, ErrConcurrentUse
	}
	defer s.mu.Unlock()

	if s.handle == nil {
		if s.inFlight {
			return nil, ErrConcurrentUse
		}
		return nil, ErrClosed
	}
	handle := s.handle
	s.handle = nil
	s.inFlight = true
	return handle, nil
}

func (s *replState) restore(handle *ffi.Repl) {
	s.mu.Lock()
	old := s.handle
	s.handle = handle
	s.inFlight = false
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

func (s *replState) clear() {
	s.mu.Lock()
	old := s.handle
	s.handle = nil
	clear(s.receivers)
	s.inFlight = false
	s.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

func (s *progressState) borrow() (*ffi.Progress, func(), error) {
	if s == nil || !s.mu.TryLock() {
		return nil, nil, ErrConcurrentUse
	}
	if s.handle == nil {
		s.mu.Unlock()
		return nil, nil, ErrClosed
	}
	return s.handle, s.mu.Unlock, nil
}

func (s *progressState) take() (*ffi.Progress, *replState, error) {
	if s == nil || !s.mu.TryLock() {
		return nil, nil, ErrConcurrentUse
	}
	defer s.mu.Unlock()

	if s.handle == nil {
		return nil, nil, ErrClosed
	}
	handle := s.handle
	s.handle = nil
	return handle, s.owner, nil
}

func consumeOpResult(result ffi.OpResult, owner *replState, print PrintCallback) (Progress, error) {
	if len(result.Prints) > 0 {
		var prints []wirePrint
		if err := unmarshalWire(result.Prints, &prints); err != nil {
			if result.Progress != nil {
				result.Progress.Close()
			}
			if result.Repl != nil {
				result.Repl.Close()
			}
			if owner != nil {
				owner.clear()
			}
			return nil, fmt.Errorf("invalid print payload: %w", err)
		}
		if print != nil {
			for _, item := range prints {
				stream := "stdout"
				if item.Stream == wirePrintStderr {
					stream = "stderr"
				}
				print(stream, item.Text)
			}
		}
	}

	if result.Error != nil {
		if owner != nil {
			if result.Repl != nil {
				owner.restore(result.Repl)
			} else {
				owner.clear()
			}
		} else if result.Repl != nil {
			result.Repl.Close()
		}
		if result.Progress != nil {
			result.Progress.Close()
		}
		return nil, newError(result.Error)
	}

	if result.Progress == nil {
		if owner != nil {
			owner.clear()
		}
		if result.Repl != nil {
			result.Repl.Close()
		}
		return nil, fmt.Errorf("monty ffi returned no progress handle")
	}

	return progressFromResult(result.Progress, result.ProgressPayload, owner)
}

func progressFromResult(handle *ffi.Progress, payload []byte, owner *replState) (Progress, error) {
	if len(payload) == 0 {
		handle.Close()
		if owner != nil {
			owner.clear()
		}
		return nil, fmt.Errorf("monty ffi returned no progress payload")
	}

	var desc wireProgressPayload
	if err := unmarshalWire(payload, &desc); err != nil {
		handle.Close()
		if owner != nil {
			owner.clear()
		}
		return nil, fmt.Errorf("invalid progress payload: %w", err)
	}

	if desc.Version != wireVersion {
		handle.Close()
		if owner != nil {
			owner.clear()
		}
		return nil, fmt.Errorf("unsupported progress wire version %d, expected %d", desc.Version, wireVersion)
	}

	if desc.Variant == wireProgressComplete {
		if desc.Output == nil {
			handle.Close()
			if owner != nil {
				owner.clear()
			}
			return nil, fmt.Errorf("complete progress payload is missing output")
		}
		output, err := desc.Output.toPublic()
		if err != nil {
			handle.Close()
			if owner != nil {
				owner.clear()
			}
			return nil, err
		}
		if owner != nil {
			result := handle.TakeRepl()
			handle.Close()
			if result.Error != nil {
				owner.clear()
				return nil, newError(result.Error)
			}
			owner.restore(result.Repl)
		} else {
			handle.Close()
		}
		return &Complete{
			Output:     output,
			ScriptName: desc.ScriptName,
			IsRepl:     desc.IsRepl,
		}, nil
	}
	base := progressBase{
		state:    &progressState{handle: handle, owner: owner},
		Position: desc.Position,
	}

	switch desc.Variant {
	case wireProgressFunctionCall:
		args, kwargs, err := desc.Call.toPublic()
		if err != nil {
			handle.Close()
			if owner != nil {
				owner.clear()
			}
			return nil, err
		}
		return &Snapshot{
			progressBase:    base,
			FunctionName:    desc.FunctionName,
			Args:            args,
			Kwargs:          kwargs,
			CallID:          desc.CallID,
			IsOSFunction:    desc.IsOSFunction,
			IsMethodCall:    desc.ObjectID != "",
			ObjectID:        desc.ObjectID,
			SystemSleep:     desc.SleepNS,
			AllowEagerAwait: desc.AllowEagerAwait,
		}, nil
	case wireProgressNameLookup:
		return &NameLookupSnapshot{
			progressBase: base,
			VariableName: desc.VariableName,
			ObjectID:     desc.ObjectID,
		}, nil
	case wireProgressFuture:
		return &FutureSnapshot{
			progressBase:   base,
			pendingCallIDs: append([]uint32(nil), desc.PendingCallIDs...),
		}, nil
	default:
		handle.Close()
		if owner != nil {
			owner.clear()
		}
		return nil, fmt.Errorf("unknown progress variant %q", desc.Variant)
	}
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func optionalInt(value int) *int {
	if value == 0 {
		return nil
	}
	return &value
}

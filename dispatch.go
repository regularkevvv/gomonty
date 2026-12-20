package monty

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type dispatchConfig struct {
	functions map[string]ExternalFunction
	receivers receiverRegistry
	os        OSHandler
	print     PrintCallback
}

type restorableProgress interface {
	restoreOwner() error
}

type waitOutcome struct {
	callID uint32
	result Result
}

func dispatchLoop(ctx context.Context, progress Progress, cfg dispatchConfig) (Value, error) {
	// Most calls never suspend on a future. Only create a waiter context
	// and channel when Monty actually asks for the first pending result.
	var waitCtx context.Context
	var outcomes chan waitOutcome
	waiters := make(map[uint32]Waiter)
	for {
		if err := ctx.Err(); err != nil {
			return Value{}, restoreProgressOwner(progress, err)
		}
		switch current := progress.(type) {
		case *Complete:
			return current.Output, nil
		case *Snapshot:
			result, err := dispatchSnapshot(ctx, current, cfg)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			if result.wirePending() {
				waiters[current.CallID] = result.waiterValue()
			}
			response, err := newWireCallResult(result, cfg.receivers)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			payload, err := marshalWire(response)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			progress, err = current.resumeCall(ctx, payload, cfg.print)
			if err != nil {
				return Value{}, err
			}
		case *NameLookupSnapshot:
			response := wireLookupResult{Kind: wireLookupResultUndefined}
			// A lazy attribute must never resolve to an unrelated global function.
			if current.ObjectID == "" && cfg.functions[current.VariableName] != nil {
				var err error
				response, err = newWireLookupResult(FunctionValue(Function{Name: current.VariableName}), cfg.receivers)
				if err != nil {
					return Value{}, restoreProgressOwner(current, err)
				}
			}
			payload, err := marshalWire(response)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			progress, err = current.resumeLookup(ctx, payload, cfg.print)
			if err != nil {
				return Value{}, err
			}
		case *FutureSnapshot:
			if outcomes == nil {
				var cancel context.CancelFunc
				waitCtx, cancel = context.WithCancel(ctx)
				defer cancel()
				outcomes = make(chan waitOutcome)
			}
			results, err := waitForFutureResults(waitCtx, current.pendingCallIDs, waiters, outcomes)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			response, err := newWireFutureResults(results, cfg.receivers)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			payload, err := marshalWire(response)
			if err != nil {
				return Value{}, restoreProgressOwner(current, err)
			}
			progress, err = current.resumeFutures(ctx, payload, cfg.print)
			if err != nil {
				return Value{}, err
			}
		default:
			return Value{}, fmt.Errorf("unsupported progress type %T", current)
		}
	}
}

type sleepWaiter struct{ deadline time.Time }

func (w sleepWaiter) Wait(ctx context.Context) Result {
	timer := time.NewTimer(time.Until(w.deadline))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	return Return(None())
}

func dispatchSnapshot(ctx context.Context, snapshot *Snapshot, cfg dispatchConfig) (Result, error) {
	if snapshot.IsOSFunction {
		if delay := snapshot.SystemSleep; delay != nil {
			// The pool caps this delay and charges the session before suspension.
			waiter := sleepWaiter{deadline: time.Now().Add(*delay)}
			if OSFunction(snapshot.FunctionName) == OSAsyncSystemSleep {
				return Pending(waiter), nil
			}
			return waiter.Wait(ctx), ctx.Err()
		}
		if cfg.os == nil {
			return NotHandled(), nil
		}
		return normalizeCallbackResult(cfg.os(ctx, OSCall{
			Function: OSFunction(snapshot.FunctionName), Args: snapshot.Args, Kwargs: snapshot.Kwargs,
			CallID: snapshot.CallID, Position: snapshot.Position,
		}))
	}
	call := Call{
		FunctionName: snapshot.FunctionName, Args: snapshot.Args, Kwargs: snapshot.Kwargs,
		CallID: snapshot.CallID, IsMethodCall: snapshot.IsMethodCall,
		ObjectID: snapshot.ObjectID, Position: snapshot.Position,
	}
	handler := cfg.functions[call.FunctionName]
	if call.IsMethodCall {
		receiver := cfg.receivers[call.ObjectID]
		var methods map[string]MethodHandler
		switch obj := receiver.data.(type) {
		case Instance:
			methods = obj.Methods
		case Class:
			methods = obj.Methods
		case Dataclass:
			methods = obj.Methods
		}
		handler = methods[call.FunctionName]
		if handler == nil {
			message := fmt.Sprintf("host object has no method %q", call.FunctionName)
			return Raise(Exception{Type: "AttributeError", Arg: &message}), nil
		}
		// Preserve the high-level method callback convention that self is args[0].
		call.Args = append([]Value{receiver}, call.Args...)
	}
	if handler == nil {
		message := fmt.Sprintf("unable to find %q in external functions", call.FunctionName)
		return Raise(Exception{Type: "LookupError", Arg: &message}), nil
	}
	result, err := normalizeCallbackResult(handler(ctx, call))
	if result.IsNotHandled() {
		return Result{}, errors.New("only OS calls can be declined")
	}
	return result, err
}

// Keep one waiter per ID across successive suspensions. Re-running a slower
// waiter when its sibling resolves can duplicate host side effects.
func waitForFutureResults(ctx context.Context, pending []uint32, waiters map[uint32]Waiter, outcomes chan waitOutcome) (map[uint32]Result, error) {
	registered := false
	for _, id := range pending {
		waiter, ok := waiters[id]
		if !ok {
			continue
		}
		registered = true
		if waiter == nil {
			continue
		} // already running
		waiters[id] = nil
		go func() {
			outcome := waitOutcome{callID: id, result: waiter.Wait(ctx)}
			select {
			case outcomes <- outcome:
			case <-ctx.Done():
			}
		}()
	}
	if !registered {
		return nil, fmt.Errorf("no waiters registered for pending call IDs %v", pending)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case ready := <-outcomes:
		delete(waiters, ready.callID)
		if ready.result.wirePending() || ready.result.IsNotHandled() {
			return nil, fmt.Errorf("waiter %d must return a value or exception", ready.callID)
		}
		return map[uint32]Result{ready.callID: ready.result}, nil
	}
}

func normalizeCallbackResult(result Result, err error) (Result, error) {
	if err != nil {
		return Raise(exceptionFromError(err)), nil
	}
	if result.wirePending() && result.waiterValue() == nil {
		return Result{}, errors.New("pending callback result is missing a waiter")
	}
	return result, nil
}

func restoreProgressOwner(progress Progress, err error) error {
	restorable, ok := progress.(restorableProgress)
	if !ok {
		return err
	}
	if restoreErr := restorable.restoreOwner(); restoreErr != nil {
		return errors.Join(err, restoreErr)
	}
	return err
}

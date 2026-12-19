//! Minimal native shell for Monty's published subprocess worker protocol.
//!
//! Only this executable runs Python. The bridge also links the parser for
//! synchronous syntax diagnostics from monty.New.

use std::{env, ffi::OsStr, io, panic, process::ExitCode, thread};

use monty_proto::{
    FrameError, FrameReader, pb,
    worker::{
        EventSink, HandleOutcome, SessionBudget, Worker, fatal_error_event, protocol_violation,
    },
    write_frame,
};

// A protocol bump requires reviewing the Go wire, worker events and saved states.
const _: () = assert!(monty_proto::PROTOCOL_VERSION == 9);

#[global_allocator]
static ALLOC: monty_alloc::LimitedAllocator = monty_alloc::LimitedAllocator;

fn main() -> ExitCode {
    let mut args = env::args_os();
    let _program = args.next();
    if args.next().as_deref() != Some(OsStr::new("subprocess")) || args.next().is_some() {
        eprintln!("usage: gomonty-worker subprocess");
        return ExitCode::FAILURE;
    }
    // Match monty-runtime's recursion budget, including on Windows where
    // the main thread's default stack is much smaller.
    thread::Builder::new()
        .name("gomonty-worker".into())
        .stack_size(16 * 1024 * 1024)
        .spawn(run)
        .expect("start Monty worker thread")
        .join()
        .unwrap_or(ExitCode::from(101))
}

fn run() -> ExitCode {
    install_panic_hook();
    let mut reader = FrameReader::new(io::stdin().lock());
    let mut child = Worker::default();
    let mut sink = StdoutSink;
    set_budget(child.session_budget());

    loop {
        match reader.read::<pb::ClientRequest>() {
            Ok(Some(request)) => {
                let outcome = child.handle(request, &mut sink);
                // A reset or restore can change the limit. Use the worker's
                // accepted state, never an unvalidated request.
                set_budget(child.session_budget());
                match outcome {
                    Ok(HandleOutcome::Continue) => {}
                    Ok(HandleOutcome::Shutdown) => return ExitCode::SUCCESS,
                    Ok(HandleOutcome::Fatal) => return ExitCode::from(4),
                    Err(FrameError::FrameTooLarge { len, max }) => {
                        fatal(
                            &child,
                            &mut sink,
                            &format!(
                                "response frame of {len} bytes exceeds maximum of {max} bytes"
                            ),
                        );
                        return ExitCode::from(2);
                    }
                    Err(_) => return ExitCode::from(3),
                }
            }
            Ok(None) => return ExitCode::SUCCESS,
            Err(FrameError::Decode(err)) => {
                if sink
                    .send(&protocol_violation(&format!("malformed request: {err}")))
                    .is_err()
                {
                    return ExitCode::from(3);
                }
            }
            Err(err) => {
                fatal(
                    &child,
                    &mut sink,
                    &format!("malformed request frame: {err}"),
                );
                return ExitCode::from(2);
            }
        }
    }
}

struct StdoutSink;

impl EventSink for StdoutSink {
    fn send(&mut self, event: &pb::WorkerEvent) -> Result<(), FrameError> {
        write_frame(&mut io::stdout(), event)
    }

    fn session_opened(&mut self, budget: SessionBudget) {
        // Configure can carry its first feed in the same request.
        set_budget(budget);
    }
}

fn set_budget(budget: SessionBudget) {
    let limit = monty_types::memory_limit_with_headroom(budget.max_memory, budget.type_check);
    monty_alloc::set_hard_limit(limit).expect("worker requires LimitedAllocator");
}

fn fatal(child: &Worker, sink: &mut impl EventSink, message: &str) {
    eprintln!("gomonty worker fatal error: {message}");
    let _ = sink.send(&child.fatal_event(message));
}

fn install_panic_hook() {
    let default_hook = panic::take_hook();
    panic::set_hook(Box::new(move |info| {
        let _ = write_frame(
            &mut io::stdout(),
            &fatal_error_event(&format!("child panicked: {info}")),
        );
        default_hook(info);
    }));
}

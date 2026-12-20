//! C ABI for the cgo-free Go bindings to Monty.
//!
//! The shared library is only the host-side protocol bridge. Python code is
//! parsed here for the `New` compatibility contract, but it is always executed
//! by a version-matched `gomonty-worker` subprocess through `monty-pool`.

// Every exported function is a C ABI entrypoint whose foreign caller owns the
// raw-pointer validity contract. Keeping those symbols safe at the Rust type
// level matches cbindgen's C surface; each dereference remains in an explicit
// unsafe block below.
#![allow(clippy::not_unsafe_ptr_arg_deref)]

mod wire;

use std::{
    any::Any,
    collections::BTreeMap,
    ffi::{CStr, c_char},
    mem,
    panic::{AssertUnwindSafe, catch_unwind},
    path::PathBuf,
    ptr,
    sync::{Arc, OnceLock},
};

use monty::MontyRun;
use monty_pool::{
    Checkout, Pool, PoolConfig, PoolError, ReplConfig, ResumeValue, TurnEvent, on_print_sync,
};
use monty_type_checking::{SourceFile, TypeChecker};
use monty_types::{
    AssertMessageAnnotations, CompileOptions as MontyCompileOptions, DateTimeSource, ExcType,
    MontyException, MontyObject, NameLookupResult, OsPolicy, PrintStream, SandboxTimeZone,
    TypeCheckingConfig,
};
use wire::{
    WIRE_CALL_RESULT_EXCEPTION, WIRE_CALL_RESULT_PENDING, WIRE_CALL_RESULT_RETURN,
    WIRE_LOOKUP_RESULT_EXCEPTION, WIRE_LOOKUP_RESULT_UNDEFINED, WIRE_LOOKUP_RESULT_VALUE,
    WIRE_PRINT_STDERR, WIRE_PRINT_STDOUT, WIRE_PROGRESS_COMPLETE, WIRE_PROGRESS_FUNCTION_CALL,
    WIRE_PROGRESS_FUTURE, WIRE_PROGRESS_NAME_LOOKUP, WireCallResult, WireCompileOptions,
    WireErrorSummary, WireFeedOptions, WireFutureResults, WireLookupResult, WirePrint,
    WireProgressPayload, WireReplOptions, WireStartOptions, WireValue,
};

// Version 2 uses Monty's graph values and the protocol-9 snapshot format.
const STATE_VERSION: u32 = 2;

// Foreign calls can arrive on different OS threads. The pool, its child IO,
// and refill tasks must share a runtime that outlives every checkout.
fn wait_for<T>(operation: impl Future<Output = Result<T, PoolError>>) -> Result<T, PoolError> {
    static RUNTIME: OnceLock<std::io::Result<tokio::runtime::Runtime>> = OnceLock::new();
    let runtime = RUNTIME
        .get_or_init(|| {
            tokio::runtime::Builder::new_multi_thread()
                .worker_threads(2)
                .enable_all()
                .build()
        })
        .as_ref()
        .map_err(|err| PoolError::Spawn(format!("initialize Tokio: {err}")))?;
    runtime.block_on(operation)
}

static DEFAULT_POOL: OnceLock<Arc<Pool>> = OnceLock::new();

/// Opaque runner handle for Go.
pub struct MontyGoRunner {
    code: String,
    options: WireCompileOptions,
}

/// Opaque REPL handle for Go.
pub struct MontyGoRepl {
    inner: Option<ReplSession>,
}

/// Opaque in-flight progress handle for Go.
pub struct MontyGoProgress {
    inner: Option<StoredProgress>,
}

/// Opaque error handle for Go.
pub struct MontyGoError {
    inner: FfiError,
}

struct ReplSession {
    pool: Arc<Pool>,
    checkout: Checkout,
    options: WireReplOptions,
    script_name: String,
    /// Last known idle state. It is the rollback point for an in-flight feed
    /// and the recovery point when a worker dies.
    checkpoint: Vec<u8>,
}

enum StoredProgress {
    Active(ActiveProgress),
    Complete(CompleteProgress),
}

struct ActiveProgress {
    pool: Arc<Pool>,
    checkout: Checkout,
    event: TurnEvent,
    options: WireReplOptions,
    script_name: String,
    is_repl: bool,
    rollback: Option<Vec<u8>>,
}

struct CompleteProgress {
    output: MontyObject,
    script_name: String,
    is_repl: bool,
    repl: Option<ReplSession>,
}

type RecoveredRepl = Option<Box<MontyGoRepl>>;
type ProgressFailure = (FfiError, RecoveredRepl);
type OperationFailure = (FfiError, RecoveredRepl, Vec<WirePrint>);

#[derive(Debug)]
enum FfiError {
    Exception(MontyException),
    Typing(String),
    Api(String),
}

#[derive(serde::Serialize, serde::Deserialize)]
struct RunnerEnvelope {
    version: u32,
    code: String,
    options: WireCompileOptions,
}

#[derive(serde::Serialize, serde::Deserialize)]
struct ReplEnvelope {
    version: u32,
    #[serde(with = "serde_bytes")]
    state: Vec<u8>,
    options: WireReplOptions,
    script_name: String,
}

#[derive(serde::Serialize, serde::Deserialize)]
struct SnapshotEnvelope {
    version: u32,
    #[serde(with = "serde_bytes")]
    state: Vec<u8>,
    options: WireReplOptions,
    script_name: String,
    is_repl: bool,
    rollback: Option<Vec<u8>>,
}

/// Heap-allocated bytes returned through the C ABI.
#[repr(C)]
pub struct MontyGoBytes {
    pub ptr: *mut u8,
    pub len: usize,
}

/// Result of runner construction or loading.
#[repr(C)]
pub struct MontyGoRunnerResult {
    pub runner: *mut MontyGoRunner,
    pub error: *mut MontyGoError,
}

/// Result of REPL construction or loading.
#[repr(C)]
pub struct MontyGoReplResult {
    pub repl: *mut MontyGoRepl,
    pub error: *mut MontyGoError,
}

/// Result of start/resume/feed operations.
#[repr(C)]
pub struct MontyGoOpResult {
    pub progress: *mut MontyGoProgress,
    pub progress_payload: MontyGoBytes,
    pub error: *mut MontyGoError,
    pub repl: *mut MontyGoRepl,
    /// MessagePack encoded `Vec<WirePrint>`, or a null buffer for no output.
    pub prints: MontyGoBytes,
}

impl MontyGoBytes {
    fn empty() -> Self {
        Self {
            ptr: ptr::null_mut(),
            len: 0,
        }
    }

    fn from_vec(bytes: Vec<u8>) -> Self {
        if bytes.is_empty() {
            return Self::empty();
        }
        let mut bytes = bytes.into_boxed_slice();
        let result = Self {
            ptr: bytes.as_mut_ptr(),
            len: bytes.len(),
        };
        mem::forget(bytes);
        result
    }
}

impl MontyGoRunnerResult {
    fn ok(runner: MontyGoRunner) -> Self {
        Self {
            runner: Box::into_raw(Box::new(runner)),
            error: ptr::null_mut(),
        }
    }

    fn err(error: FfiError) -> Self {
        Self {
            runner: ptr::null_mut(),
            error: error_ptr(error),
        }
    }
}

impl MontyGoReplResult {
    fn ok(repl: MontyGoRepl) -> Self {
        Self {
            repl: Box::into_raw(Box::new(repl)),
            error: ptr::null_mut(),
        }
    }

    fn err(error: FfiError) -> Self {
        Self {
            repl: ptr::null_mut(),
            error: error_ptr(error),
        }
    }
}

impl MontyGoOpResult {
    fn ok(progress: StoredProgress, prints: &[WirePrint]) -> Self {
        let progress_payload = match encode_wire(&progress.describe()) {
            Ok(payload) => payload,
            Err(error) => return Self::err(error, None, prints),
        };
        Self {
            progress: Box::into_raw(Box::new(MontyGoProgress {
                inner: Some(progress),
            })),
            progress_payload,
            error: ptr::null_mut(),
            repl: ptr::null_mut(),
            prints: encode_prints(prints),
        }
    }

    fn err(error: FfiError, repl: RecoveredRepl, prints: &[WirePrint]) -> Self {
        Self {
            progress: ptr::null_mut(),
            progress_payload: MontyGoBytes::empty(),
            error: error_ptr(error),
            repl: repl.map_or(ptr::null_mut(), Box::into_raw),
            prints: encode_prints(prints),
        }
    }
}

fn encode_prints(prints: &[WirePrint]) -> MontyGoBytes {
    if prints.is_empty() {
        return MontyGoBytes::empty();
    }
    rmp_serde::to_vec_named(prints).map_or_else(|_| MontyGoBytes::empty(), MontyGoBytes::from_vec)
}

fn error_ptr(error: FfiError) -> *mut MontyGoError {
    Box::into_raw(Box::new(MontyGoError { inner: error }))
}

fn panic_error(payload: &Box<dyn Any + Send>) -> FfiError {
    let message = if let Some(message) = payload.downcast_ref::<&str>() {
        (*message).to_owned()
    } else if let Some(message) = payload.downcast_ref::<String>() {
        message.clone()
    } else {
        "panic payload was not a string".to_owned()
    };
    FfiError::Api(format!("monty-go ffi panicked: {message}"))
}

/// Go can enter on a musl pthread with only 128 KiB of native stack.
/// Recovery polls nested pool futures and can exhaust that stack before
/// the worker receives a request. Grow on the same thread so borrowed
/// buffers and the synchronous C ABI retain their original lifetimes.
fn catch_ffi<T>(f: impl FnOnce() -> T) -> std::thread::Result<T> {
    // Keep the large frames below the stack check, including under LTO.
    #[inline(never)]
    fn invoke<T>(f: impl FnOnce() -> T) -> T {
        f()
    }
    catch_unwind(AssertUnwindSafe(|| {
        stacker::maybe_grow(256 * 1024, 8 * 1024 * 1024, || invoke(f))
    }))
}

fn catch_runner_result(f: impl FnOnce() -> MontyGoRunnerResult) -> MontyGoRunnerResult {
    catch_ffi(f).unwrap_or_else(|payload| MontyGoRunnerResult::err(panic_error(&payload)))
}

fn catch_repl_result(f: impl FnOnce() -> MontyGoReplResult) -> MontyGoReplResult {
    catch_ffi(f).unwrap_or_else(|payload| MontyGoReplResult::err(panic_error(&payload)))
}

fn catch_op_result(f: impl FnOnce() -> MontyGoOpResult) -> MontyGoOpResult {
    catch_ffi(f).unwrap_or_else(|payload| MontyGoOpResult::err(panic_error(&payload), None, &[]))
}

fn catch_error_result(f: impl FnOnce() -> *mut MontyGoError) -> *mut MontyGoError {
    catch_ffi(f).unwrap_or_else(|payload| error_ptr(panic_error(&payload)))
}

fn catch_bytes_result(
    error_out: *mut *mut MontyGoError,
    f: impl FnOnce() -> Result<Vec<u8>, FfiError>,
) -> MontyGoBytes {
    match catch_ffi(f) {
        Ok(Ok(bytes)) => MontyGoBytes::from_vec(bytes),
        Ok(Err(error)) => {
            set_error_out(error_out, error);
            MontyGoBytes::empty()
        }
        Err(payload) => {
            set_error_out(error_out, panic_error(&payload));
            MontyGoBytes::empty()
        }
    }
}

fn set_error_out(error_out: *mut *mut MontyGoError, error: FfiError) {
    if !error_out.is_null() {
        // SAFETY: the C ABI caller owns this out pointer.
        unsafe { *error_out = error_ptr(error) };
    }
}

impl FfiError {
    fn summary(&self) -> WireErrorSummary {
        match self {
            Self::Exception(error) => WireErrorSummary::from_exception(error),
            Self::Typing(message) => WireErrorSummary {
                version: wire::WIRE_VERSION,
                kind: "typing".to_owned(),
                type_name: "TypeError".to_owned(),
                message: message.clone(),
                traceback: Vec::new(),
            },
            Self::Api(message) => WireErrorSummary {
                version: wire::WIRE_VERSION,
                kind: "api".to_owned(),
                type_name: "RuntimeError".to_owned(),
                message: message.clone(),
                traceback: Vec::new(),
            },
        }
    }

    fn display(&self, format: &str, _color: bool) -> Result<String, String> {
        // The worker renders diagnostics before they cross the process boundary.
        if let Self::Typing(message) = self {
            return Ok(message.clone());
        }
        if !matches!(format, "traceback" | "type-msg" | "msg") {
            return Err(format!(
                "invalid display format '{format}', expected 'traceback', 'type-msg', or 'msg'"
            ));
        }
        match self {
            Self::Exception(error) => match format {
                "traceback" => Ok(error.to_string()),
                "type-msg" => Ok(error.summary()),
                "msg" => Ok(error.message().unwrap_or_default().to_owned()),
                _ => unreachable!(),
            },
            Self::Typing(message) | Self::Api(message) => Ok(message.clone()),
        }
    }
}

impl From<PoolError> for FfiError {
    fn from(error: PoolError) -> Self {
        match error {
            PoolError::Runtime(error) => Self::Exception(error),
            PoolError::Typing(message) => Self::Typing(message),
            other => Self::Api(other.to_string()),
        }
    }
}

// The pool executes a one-shot runner as the first feed of a fresh REPL.
// Translate only that feed. Nested eval/exec, imports and actual REPL feeds
// retain their distinct filenames in callbacks and both traceback views.
const FIRST_FEED: &str = "<python-input-0>";

fn execution_error(error: PoolError, script_name: &str, is_repl: bool) -> FfiError {
    let PoolError::Runtime(mut exception) = error else {
        return error.into();
    };
    if is_repl
        || !exception
            .traceback()
            .iter()
            .any(|frame| frame.filename == FIRST_FEED)
    {
        return FfiError::Exception(exception);
    }
    let mut frames = exception.traceback().to_vec();
    for frame in &mut frames {
        if frame.filename == FIRST_FEED {
            script_name.clone_into(&mut frame.filename);
        }
    }
    let data = exception.take_data();
    FfiError::Exception(
        MontyException::with_traceback(exception.exc_type(), exception.into_message(), frames)
            .with_data(data),
    )
}

impl StoredProgress {
    fn describe(&self) -> WireProgressPayload {
        match self {
            Self::Active(active) => {
                describe_event(&active.event, &active.script_name, active.is_repl)
            }
            Self::Complete(complete) => WireProgressPayload {
                variant: WIRE_PROGRESS_COMPLETE,
                version: wire::WIRE_VERSION,
                script_name: complete.script_name.clone(),
                is_repl: complete.is_repl,
                output: Some(WireValue::from_monty(&complete.output)),
                ..WireProgressPayload::default()
            },
        }
    }

    fn into_repl(self) -> Result<MontyGoRepl, FfiError> {
        match self {
            Self::Complete(mut complete) if complete.is_repl => complete
                .repl
                .take()
                .map(|session| MontyGoRepl {
                    inner: Some(session),
                })
                .ok_or_else(|| {
                    FfiError::Api("completed progress no longer owns its REPL".to_owned())
                }),
            Self::Active(active) if active.is_repl => {
                let ActiveProgress {
                    pool,
                    checkout,
                    event: _,
                    options,
                    script_name,
                    is_repl: _,
                    rollback,
                } = active;
                let rollback = rollback.ok_or_else(|| {
                    FfiError::Api("REPL snapshot is missing its rollback checkpoint".to_owned())
                })?;
                // Restoring the rollback state needs a checkout. Release the
                // suspended worker first so a saturated pool cannot deadlock
                // while abandoning a snapshot.
                drop(checkout);
                restore_idle_session(pool, options, script_name, rollback)
                    .map(|session| MontyGoRepl {
                        inner: Some(session),
                    })
                    .map_err(FfiError::from)
            }
            Self::Active(_) | Self::Complete(_) => Err(FfiError::Api(
                "progress handle does not own a REPL session".to_owned(),
            )),
        }
    }
}

fn describe_event(event: &TurnEvent, script_name: &str, is_repl: bool) -> WireProgressPayload {
    let mut payload = WireProgressPayload {
        version: wire::WIRE_VERSION,
        script_name: script_name.to_owned(),
        is_repl,
        ..WireProgressPayload::default()
    };
    match event {
        TurnEvent::FunctionCall {
            function_name,
            args,
            call_id,
            allow_eager_await,
            object_id,
            position,
            ..
        } => {
            payload.variant = WIRE_PROGRESS_FUNCTION_CALL;
            payload.object_id = object_id.map(|id| id.to_string());
            payload.function_name.clone_from(function_name);
            payload.call = Some(wire::WireCallArgs::from_monty(args));
            payload.call_id = *call_id;
            payload.allow_eager_await = *allow_eager_await;
            payload.position = Some(position.clone());
        }
        TurnEvent::OsCall {
            function_name,
            args,
            call_id,
            allow_eager_await,
            position,
            system_sleep,
            ..
        } => {
            payload.variant = WIRE_PROGRESS_FUNCTION_CALL;
            payload.is_os_function = true;
            payload.function_name.clone_from(function_name);
            payload.call = Some(wire::WireCallArgs::from_monty(args));
            payload.call_id = *call_id;
            payload.allow_eager_await = *allow_eager_await;
            payload.position = Some(position.clone());
            payload.sleep_ns =
                system_sleep.map(|d| i64::try_from(d.as_nanos()).unwrap_or(i64::MAX));
        }
        TurnEvent::NameLookup {
            name,
            object_id,
            position,
            ..
        } => {
            payload.variant = WIRE_PROGRESS_NAME_LOOKUP;
            payload.variable_name.clone_from(name);
            payload.object_id = object_id.map(|id| id.to_string());
            payload.position = Some(position.clone());
        }
        TurnEvent::ResolveFutures {
            pending_call_ids,
            position,
            ..
        } => {
            payload.variant = WIRE_PROGRESS_FUTURE;
            payload.pending_call_ids.clone_from(pending_call_ids);
            payload.position = Some(position.clone());
        }
        TurnEvent::Complete(output) => {
            payload.variant = WIRE_PROGRESS_COMPLETE;
            payload.output = Some(WireValue::from_monty(output));
        }
    }
    if !is_repl
        && let Some(position) = &mut payload.position
        && position.filename == FIRST_FEED
    {
        script_name.clone_into(&mut position.filename);
    }
    payload
}

fn default_pool() -> Result<Arc<Pool>, FfiError> {
    DEFAULT_POOL
        .get()
        .cloned()
        .ok_or_else(|| FfiError::Api("Monty subprocess runtime is not initialized".to_owned()))
}

fn ensure_version(version: u32, what: &str) -> Result<(), FfiError> {
    if version == wire::WIRE_VERSION {
        Ok(())
    } else {
        Err(FfiError::Api(format!(
            "unsupported {what} wire version {version}; expected {}",
            wire::WIRE_VERSION
        )))
    }
}

fn ensure_state_version(version: u32, what: &str) -> Result<(), FfiError> {
    if version == STATE_VERSION {
        Ok(())
    } else {
        Err(FfiError::Api(format!(
            "unsupported {what} state version {version}; expected {STATE_VERSION}"
        )))
    }
}

fn repl_config(options: &WireReplOptions) -> ReplConfig {
    ReplConfig {
        script_name: options
            .script_name
            .clone()
            .unwrap_or_else(|| "main.py".to_owned()),
        limits: options.limits.clone().map(Into::into),
        type_check: options.type_check,
        type_check_stubs: options.type_check_stubs.clone(),
        type_check_config: TypeCheckingConfig {
            format: options.type_check_format,
            color: options.type_check_color,
        },
        assert_message_annotations: options.assert_message_annotations.map_or_else(
            AssertMessageAnnotations::default,
            AssertMessageAnnotations::from_max_bytes,
        ),
        // Existing callers provide their clock through the Go OS handler.
        // A named zone needs a synchronous clock to set time.tzname at import.
        os_policy: OsPolicy {
            datetime: if options.use_system_clock {
                DateTimeSource::System
            } else {
                DateTimeSource::CallHost
            },
            timezone: options
                .timezone
                .clone()
                .map_or_else(SandboxTimeZone::utc, SandboxTimeZone::Named),
            ..OsPolicy::default()
        },
        ..ReplConfig::default()
    }
}

fn new_idle_session(pool: Arc<Pool>, options: WireReplOptions) -> Result<ReplSession, PoolError> {
    let script_name = options
        .script_name
        .clone()
        .unwrap_or_else(|| "main.py".to_owned());
    let mut checkout = wait_for(pool.checkout(&repl_config(&options)))?;
    let checkpoint = wait_for(checkout.dump())?;
    Ok(ReplSession {
        pool,
        checkout,
        options,
        script_name,
        checkpoint,
    })
}

fn restore_idle_session(
    pool: Arc<Pool>,
    options: WireReplOptions,
    fallback_script_name: String,
    state: Vec<u8>,
) -> Result<ReplSession, PoolError> {
    let mut checkout = wait_for(pool.checkout(&repl_config(&options)))?;
    let (event, restored_name) =
        wait_for(checkout.restore(state.clone(), Vec::new(), &mut on_print_sync(|_, _| {})))?;
    if event.is_some() {
        return Err(PoolError::Protocol(
            "expected an idle REPL dump, found a suspended snapshot".into(),
        ));
    }
    Ok(ReplSession {
        pool,
        checkout,
        options,
        script_name: restored_name.unwrap_or(fallback_script_name),
        checkpoint: state,
    })
}

fn recover_repl(
    pool: Arc<Pool>,
    options: WireReplOptions,
    script_name: String,
    mut checkout: Checkout,
    rollback: Vec<u8>,
    failure: Option<&PoolError>,
) -> RecoveredRepl {
    // Only ordinary Python exceptions can commit partial mutations. Monty
    // explicitly provides no heap guarantees after a soft memory/time limit.
    // Treat a host-raised MemoryError or TimeoutError conservatively too.
    let current = match failure {
        Some(PoolError::Runtime(exc))
            if !matches!(exc.exc_type(), ExcType::MemoryError | ExcType::TimeoutError) =>
        {
            wait_for(checkout.dump()).ok()
        }
        _ => None,
    };
    drop(checkout);

    if let Some(state) = current
        && let Ok(session) = restore_idle_session(
            Arc::clone(&pool),
            options.clone(),
            script_name.clone(),
            state,
        )
    {
        return Some(Box::new(MontyGoRepl {
            inner: Some(session),
        }));
    }

    restore_idle_session(pool, options, script_name, rollback)
        .ok()
        .map(|session| {
            Box::new(MontyGoRepl {
                inner: Some(session),
            })
        })
}

fn collect_print(prints: &mut Vec<WirePrint>, stream: PrintStream, text: &str) {
    let stream = match stream {
        PrintStream::Stdout => WIRE_PRINT_STDOUT,
        PrintStream::Stderr => WIRE_PRINT_STDERR,
    };
    if let Some(last) = prints.last_mut()
        && last.stream == stream
    {
        last.text.push_str(text);
    } else {
        prints.push(WirePrint {
            stream,
            text: text.to_owned(),
        });
    }
}

fn extract_runner_inputs(
    names: &[String],
    mut inputs: BTreeMap<String, WireValue>,
) -> Result<Vec<(String, MontyObject)>, FfiError> {
    names
        .iter()
        .map(|name| {
            let value = inputs
                .remove(name)
                .ok_or_else(|| FfiError::Api(format!("missing required input '{name}'")))?;
            value
                .into_monty()
                .map(|value| (name.clone(), value))
                .map_err(FfiError::Api)
        })
        .collect()
}

fn extract_feed_inputs(
    inputs: BTreeMap<String, WireValue>,
) -> Result<Vec<(String, MontyObject)>, FfiError> {
    inputs
        .into_iter()
        .map(|(name, value)| {
            value
                .into_monty()
                .map(|value| (name, value))
                .map_err(FfiError::Api)
        })
        .collect()
}

fn decode_call_result(result: WireCallResult) -> Result<ResumeValue, FfiError> {
    match result.kind {
        WIRE_CALL_RESULT_RETURN => result
            .value
            .ok_or_else(|| FfiError::Api("missing return value".to_owned()))?
            .into_monty()
            .map(ResumeValue::Return)
            .map_err(FfiError::Api),
        WIRE_CALL_RESULT_EXCEPTION => Ok(ResumeValue::Error(MontyException::new(
            parse_exc_type(&result.exc_type)?,
            result.arg,
        ))),
        WIRE_CALL_RESULT_PENDING => Ok(ResumeValue::Future),
        wire::WIRE_CALL_RESULT_NOT_HANDLED => Ok(ResumeValue::NotHandled),
        wire::WIRE_CALL_RESULT_NOT_FOUND => Ok(ResumeValue::NotFound),
        wire::WIRE_CALL_RESULT_MODULE_FILE => result
            .module_file
            .map(ResumeValue::ModuleFile)
            .ok_or_else(|| FfiError::Api("missing module file".to_owned())),
        other => Err(FfiError::Api(format!("unknown call result kind: {other}"))),
    }
}

fn decode_lookup_result(result: WireLookupResult) -> Result<NameLookupResult, FfiError> {
    match result.kind {
        WIRE_LOOKUP_RESULT_VALUE => result
            .value
            .ok_or_else(|| FfiError::Api("missing lookup value".to_owned()))?
            .into_monty()
            .map(NameLookupResult::Value)
            .map_err(FfiError::Api),
        WIRE_LOOKUP_RESULT_UNDEFINED => Ok(NameLookupResult::Undefined),
        WIRE_LOOKUP_RESULT_EXCEPTION => Ok(NameLookupResult::Error(MontyException::new(
            parse_exc_type(&result.exc_type)?,
            result.arg,
        ))),
        other => Err(FfiError::Api(format!(
            "unknown lookup result kind: {other}"
        ))),
    }
}

fn decode_future_results(results: WireFutureResults) -> Result<Vec<(u32, ResumeValue)>, FfiError> {
    ensure_version(results.version, "future-results")?;
    results
        .results
        .into_iter()
        .map(|(call_id, result)| {
            let value = decode_call_result(result)?;
            if !matches!(value, ResumeValue::Return(_) | ResumeValue::Error(_)) {
                return Err(FfiError::Api(format!(
                    "future {call_id} must resolve to a return value or exception"
                )));
            }
            Ok((call_id, value))
        })
        .collect()
}

fn parse_exc_type(exc_type: &str) -> Result<ExcType, FfiError> {
    exc_type
        .parse()
        .map_err(|_| FfiError::Api(format!("unknown exception type: {exc_type}")))
}

fn type_check_runner(runner: &MontyGoRunner, prefix: Option<&str>) -> Result<(), FfiError> {
    let script_name = runner.options.script_name.as_deref().unwrap_or("main.py");
    let source = SourceFile::new(&runner.code, script_name);
    let prefix = prefix.map(|value| SourceFile::new(value, "type_stubs.py"));
    let config = TypeCheckingConfig {
        format: runner.options.type_check_format,
        color: runner.options.type_check_color,
    };
    match TypeChecker::default().run(&source, prefix.as_ref(), config) {
        Ok(None) => Ok(()),
        Ok(Some(error)) => Err(FfiError::Typing(error.to_string())),
        Err(error) => Err(FfiError::Api(error)),
    }
}

fn build_runner(code: String, mut options: WireCompileOptions) -> Result<MontyGoRunner, FfiError> {
    ensure_version(options.version, "compile-options")?;
    let script_name = options
        .script_name
        .clone()
        .unwrap_or_else(|| "main.py".to_owned());
    let inputs = options.inputs.clone().unwrap_or_default();

    // Keep the established constructor contract: syntax/compile failures are
    // reported by New, before any subprocess execution starts.
    let compile_options = MontyCompileOptions {
        assert_message_annotations: options.assert_message_annotations.map_or_else(
            AssertMessageAnnotations::default,
            AssertMessageAnnotations::from_max_bytes,
        ),
        ..MontyCompileOptions::default()
    };
    MontyRun::new(code.clone(), &script_name, inputs, compile_options)
        .map_err(FfiError::Exception)?;

    options.script_name = Some(script_name);
    let runner = MontyGoRunner { code, options };
    if runner.options.type_check {
        type_check_runner(&runner, runner.options.type_check_stubs.as_deref())?;
    }
    Ok(runner)
}

fn start_runner(
    runner: &MontyGoRunner,
    options: WireStartOptions,
) -> Result<(StoredProgress, Vec<WirePrint>), (FfiError, Vec<WirePrint>)> {
    if let Err(error) = ensure_version(options.version, "start-options") {
        return Err((error, Vec::new()));
    }
    let inputs = match extract_runner_inputs(
        runner.options.inputs.as_deref().unwrap_or_default(),
        options.inputs,
    ) {
        Ok(inputs) => inputs,
        Err(error) => return Err((error, Vec::new())),
    };
    let pool = match default_pool() {
        Ok(pool) => pool,
        Err(error) => return Err((error, Vec::new())),
    };
    let repl_options = WireReplOptions {
        version: wire::WIRE_VERSION,
        script_name: runner.options.script_name.clone(),
        timezone: runner.options.timezone.clone(),
        use_system_clock: runner.options.use_system_clock,
        limits: options.limits,
        type_check: runner.options.type_check,
        type_check_stubs: runner.options.type_check_stubs.clone(),
        type_check_format: runner.options.type_check_format,
        type_check_color: runner.options.type_check_color,
        assert_message_annotations: runner.options.assert_message_annotations,
    };
    let mut checkout = match wait_for(pool.checkout(&repl_config(&repl_options))) {
        Ok(checkout) => checkout,
        Err(error) => return Err((error.into(), Vec::new())),
    };
    let mut prints = Vec::new();
    let event = wait_for(checkout.feed_with_cwd(
        &runner.code,
        inputs,
        Vec::new(),
        options.cwd.as_deref(),
        false,
        &mut on_print_sync(|stream, text| collect_print(&mut prints, stream, text)),
    ));
    let script_name = repl_options
        .script_name
        .clone()
        .unwrap_or_else(|| "main.py".to_owned());
    let event = match event {
        Ok(event) => event,
        Err(error) => return Err((execution_error(error, &script_name, false), prints)),
    };
    match progress_from_event(
        pool,
        checkout,
        event,
        repl_options,
        script_name,
        false,
        None,
    ) {
        Ok(progress) => Ok((progress, prints)),
        Err((error, _)) => Err((error, prints)),
    }
}

fn feed_repl(
    session: ReplSession,
    code: &str,
    options: WireFeedOptions,
) -> Result<(StoredProgress, Vec<WirePrint>), OperationFailure> {
    if let Err(error) = ensure_version(options.version, "feed-options") {
        return Err((
            error,
            Some(Box::new(MontyGoRepl {
                inner: Some(session),
            })),
            Vec::new(),
        ));
    }
    let inputs = match extract_feed_inputs(options.inputs) {
        Ok(inputs) => inputs,
        Err(error) => {
            return Err((
                error,
                Some(Box::new(MontyGoRepl {
                    inner: Some(session),
                })),
                Vec::new(),
            ));
        }
    };

    let ReplSession {
        pool,
        mut checkout,
        options: repl_options,
        script_name,
        checkpoint,
    } = session;
    let rollback = checkpoint;
    let mut prints = Vec::new();
    let event = wait_for(checkout.feed_with_cwd(
        code,
        inputs,
        Vec::new(),
        options.cwd.as_deref(),
        options.skip_type_check,
        &mut on_print_sync(|stream, text| collect_print(&mut prints, stream, text)),
    ));
    let event = match event {
        Ok(event) => event,
        Err(error) => {
            let repl = recover_repl(
                Arc::clone(&pool),
                repl_options,
                script_name,
                checkout,
                rollback,
                Some(&error),
            );
            return Err((error.into(), repl, prints));
        }
    };

    match progress_from_event(
        pool,
        checkout,
        event,
        repl_options,
        script_name,
        true,
        Some(rollback),
    ) {
        Ok(progress) => Ok((progress, prints)),
        Err((error, repl)) => Err((error, repl, prints)),
    }
}

fn progress_from_event(
    pool: Arc<Pool>,
    mut checkout: Checkout,
    event: TurnEvent,
    options: WireReplOptions,
    script_name: String,
    is_repl: bool,
    rollback: Option<Vec<u8>>,
) -> Result<StoredProgress, ProgressFailure> {
    match event {
        TurnEvent::Complete(output) if is_repl => {
            let checkpoint = match wait_for(checkout.dump()) {
                Ok(checkpoint) => checkpoint,
                Err(error) => {
                    let repl = rollback.and_then(|rollback| {
                        recover_repl(
                            Arc::clone(&pool),
                            options.clone(),
                            script_name.clone(),
                            checkout,
                            rollback,
                            Some(&error),
                        )
                    });
                    return Err((error.into(), repl));
                }
            };
            Ok(StoredProgress::Complete(CompleteProgress {
                output,
                script_name: script_name.clone(),
                is_repl: true,
                repl: Some(ReplSession {
                    pool,
                    checkout,
                    options,
                    script_name,
                    checkpoint,
                }),
            }))
        }
        TurnEvent::Complete(output) => {
            wait_for(checkout.finish()).map_err(|error| (error.into(), None))?;
            Ok(StoredProgress::Complete(CompleteProgress {
                output,
                script_name,
                is_repl: false,
                repl: None,
            }))
        }
        event => Ok(StoredProgress::Active(ActiveProgress {
            pool,
            checkout,
            event,
            options,
            script_name,
            is_repl,
            rollback,
        })),
    }
}

fn advance_progress(
    active: ActiveProgress,
    operation: impl FnOnce(&mut Checkout, &mut Vec<WirePrint>) -> Result<TurnEvent, PoolError>,
) -> Result<(StoredProgress, Vec<WirePrint>), OperationFailure> {
    let ActiveProgress {
        pool,
        mut checkout,
        event: _,
        options,
        script_name,
        is_repl,
        rollback,
    } = active;
    let mut prints = Vec::new();
    let event = operation(&mut checkout, &mut prints);
    let event = match event {
        Ok(event) => event,
        Err(error) => {
            let repl = if is_repl {
                rollback.and_then(|rollback| {
                    recover_repl(
                        Arc::clone(&pool),
                        options.clone(),
                        script_name.clone(),
                        checkout,
                        rollback,
                        Some(&error),
                    )
                })
            } else {
                None
            };
            return Err((execution_error(error, &script_name, is_repl), repl, prints));
        }
    };
    match progress_from_event(
        pool,
        checkout,
        event,
        options,
        script_name,
        is_repl,
        rollback,
    ) {
        Ok(progress) => Ok((progress, prints)),
        Err((error, repl)) => Err((error, repl, prints)),
    }
}

fn restore_active(
    envelope: SnapshotEnvelope,
) -> Result<(StoredProgress, Vec<WirePrint>), FfiError> {
    ensure_state_version(envelope.version, "snapshot")?;
    ensure_version(envelope.options.version, "repl-options")?;
    if envelope.is_repl && envelope.rollback.is_none() {
        return Err(FfiError::Api(
            "REPL snapshot is missing its rollback checkpoint".to_owned(),
        ));
    }
    let pool = default_pool()?;
    let mut checkout =
        wait_for(pool.checkout(&repl_config(&envelope.options))).map_err(FfiError::from)?;
    let mut prints = Vec::new();
    let (event, restored_name) = wait_for(checkout.restore(
        envelope.state,
        Vec::new(),
        &mut on_print_sync(|stream, text| {
            collect_print(&mut prints, stream, text);
        }),
    ))
    .map_err(FfiError::from)?;
    let event = event.ok_or_else(|| {
        FfiError::Api("expected a suspended snapshot, found an idle REPL dump".to_owned())
    })?;
    Ok((
        StoredProgress::Active(ActiveProgress {
            pool,
            checkout,
            event,
            options: envelope.options,
            script_name: restored_name.unwrap_or(envelope.script_name),
            is_repl: envelope.is_repl,
            rollback: envelope.rollback,
        }),
        prints,
    ))
}

fn decode_wire<T: serde::de::DeserializeOwned>(bytes: &[u8]) -> Result<T, FfiError> {
    rmp_serde::from_slice(bytes)
        .map_err(|error| FfiError::Api(format!("invalid wire payload: {error}")))
}

fn encode_wire<T: serde::Serialize>(value: &T) -> Result<MontyGoBytes, FfiError> {
    rmp_serde::to_vec_named(value)
        .map(MontyGoBytes::from_vec)
        .map_err(|error| FfiError::Api(format!("failed to encode wire payload: {error}")))
}

fn encode_state<T: serde::Serialize>(value: &T) -> Result<Vec<u8>, FfiError> {
    rmp_serde::to_vec_named(value)
        .map_err(|error| FfiError::Api(format!("failed to encode state: {error}")))
}

fn decode_state<T: serde::de::DeserializeOwned>(bytes: &[u8]) -> Result<T, FfiError> {
    rmp_serde::from_slice(bytes).map_err(|error| FfiError::Api(format!("invalid state: {error}")))
}

unsafe fn slice_from_raw<'a>(ptr: *const u8, len: usize) -> &'a [u8] {
    if ptr.is_null() || len == 0 {
        &[]
    } else {
        // SAFETY: the C ABI caller guarantees a valid buffer for this call.
        unsafe { std::slice::from_raw_parts(ptr, len) }
    }
}

unsafe fn string_from_cstr<'a>(ptr: *const c_char) -> Result<&'a str, FfiError> {
    if ptr.is_null() {
        return Err(FfiError::Api("expected non-null C string".to_owned()));
    }
    // SAFETY: the C ABI caller guarantees a NUL-terminated string.
    unsafe { CStr::from_ptr(ptr) }
        .to_str()
        .map_err(|error| FfiError::Api(format!("invalid UTF-8 string: {error}")))
}

fn decode_utf8<'a>(bytes: &'a [u8], field: &str) -> Result<&'a str, FfiError> {
    std::str::from_utf8(bytes)
        .map_err(|error| FfiError::Api(format!("{field} is not valid UTF-8: {error}")))
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_bytes_free(ptr: *mut u8, len: usize) {
    if !ptr.is_null() && len > 0 {
        let slice = std::ptr::slice_from_raw_parts_mut(ptr, len);
        // SAFETY: `MontyGoBytes::from_vec` leaked this exact boxed slice.
        unsafe { drop(Box::from_raw(slice)) };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_free(runner: *mut MontyGoRunner) {
    if !runner.is_null() {
        // SAFETY: created by `Box::into_raw`.
        unsafe { drop(Box::from_raw(runner)) };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_free(repl: *mut MontyGoRepl) {
    if !repl.is_null() {
        let _ = catch_ffi(|| {
            // SAFETY: created by `Box::into_raw`.
            let mut repl = unsafe { Box::from_raw(repl) };
            if let Some(session) = repl.inner.take() {
                // An idle session can safely return its worker to the pool. Errors
                // cannot cross a destructor boundary; `finish` already discards a
                // worker on reset failure, keeping the pool healthy.
                let _ = wait_for(session.checkout.finish());
            }
        });
    }
}

/// Returns the local worker PID for diagnostics/tests, or zero when the REPL
/// is empty or uses a non-process transport.
#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_worker_pid(repl: *const MontyGoRepl) -> u32 {
    if repl.is_null() {
        return 0;
    }
    // SAFETY: caller passes a live REPL handle.
    let repl = unsafe { &*repl };
    repl.inner
        .as_ref()
        .and_then(|session| session.checkout.pid())
        .unwrap_or(0)
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_free(progress: *mut MontyGoProgress) {
    if !progress.is_null() {
        // Dropping a suspended checkout can also enter the pool.
        let _ = catch_ffi(|| {
            // SAFETY: created by `Box::into_raw`.
            unsafe { drop(Box::from_raw(progress)) };
        });
    }
}

/// Returns the local worker PID for an in-flight/REPL-complete progress
/// handle, or zero when no worker is owned.
#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_worker_pid(progress: *const MontyGoProgress) -> u32 {
    if progress.is_null() {
        return 0;
    }
    // SAFETY: caller passes a live progress handle.
    let progress = unsafe { &*progress };
    match progress.inner.as_ref() {
        Some(StoredProgress::Active(active)) => active.checkout.pid().unwrap_or(0),
        Some(StoredProgress::Complete(complete)) => complete
            .repl
            .as_ref()
            .and_then(|session| session.checkout.pid())
            .unwrap_or(0),
        None => 0,
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_error_free(error: *mut MontyGoError) {
    if !error.is_null() {
        // SAFETY: created by `Box::into_raw`.
        unsafe { drop(Box::from_raw(error)) };
    }
}

/// Initializes the process-wide default subprocess pool. The Go loader calls
/// this immediately after extracting the version-matched worker executable.
#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runtime_init(
    worker_path_ptr: *const u8,
    worker_path_len: usize,
) -> *mut MontyGoError {
    catch_error_result(|| {
        if DEFAULT_POOL.get().is_some() {
            return ptr::null_mut();
        }
        // SAFETY: the caller keeps the worker-path buffer live for this call.
        let bytes = unsafe { slice_from_raw(worker_path_ptr, worker_path_len) };
        let path = match decode_utf8(bytes, "worker path") {
            Ok(path) => PathBuf::from(path),
            Err(error) => return error_ptr(error),
        };
        let pool = match wait_for(Pool::new(PoolConfig::subprocess(path))) {
            Ok(pool) => Arc::new(pool),
            Err(error) => return error_ptr(error.into()),
        };
        let _ = DEFAULT_POOL.set(pool);
        ptr::null_mut()
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_error_json(error: *const MontyGoError, out: *mut MontyGoBytes) {
    let bytes = if error.is_null() {
        MontyGoBytes::empty()
    } else {
        // SAFETY: caller passes a live error handle.
        let error = unsafe { &*error };
        serde_json::to_vec(&error.inner.summary())
            .map_or_else(|_| MontyGoBytes::empty(), MontyGoBytes::from_vec)
    };
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_error_display(
    error: *const MontyGoError,
    format: *const c_char,
    color: bool,
    out: *mut MontyGoBytes,
) {
    let bytes = if error.is_null() {
        MontyGoBytes::empty()
    } else {
        // SAFETY: caller passes a live error handle.
        let error = unsafe { &*error };
        // SAFETY: the caller provides a NUL-terminated format string.
        let format = unsafe { string_from_cstr(format) }.unwrap_or("traceback");
        MontyGoBytes::from_vec(
            error
                .inner
                .display(format, color)
                .unwrap_or_else(|display_error| display_error)
                .into_bytes(),
        )
    };
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_new(
    code_ptr: *const u8,
    code_len: usize,
    options_ptr: *const u8,
    options_len: usize,
    out: *mut MontyGoRunnerResult,
) {
    let result = catch_runner_result(|| {
        // SAFETY: the caller keeps both input buffers live for this call.
        let code = unsafe { slice_from_raw(code_ptr, code_len) };
        // SAFETY: the caller keeps both input buffers live for this call.
        let options = unsafe { slice_from_raw(options_ptr, options_len) };
        let code = match decode_utf8(code, "code") {
            Ok(code) => code.to_owned(),
            Err(error) => return MontyGoRunnerResult::err(error),
        };
        let options = match decode_wire(options) {
            Ok(options) => options,
            Err(error) => return MontyGoRunnerResult::err(error),
        };
        match build_runner(code, options) {
            Ok(runner) => MontyGoRunnerResult::ok(runner),
            Err(error) => MontyGoRunnerResult::err(error),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_load(
    data_ptr: *const u8,
    data_len: usize,
    out: *mut MontyGoRunnerResult,
) {
    let result = catch_runner_result(|| {
        // SAFETY: the caller keeps the serialized runner live for this call.
        let data = unsafe { slice_from_raw(data_ptr, data_len) };
        let envelope: RunnerEnvelope = match decode_state(data) {
            Ok(envelope) => envelope,
            Err(error) => return MontyGoRunnerResult::err(error),
        };
        if let Err(error) = ensure_state_version(envelope.version, "runner") {
            return MontyGoRunnerResult::err(error);
        }
        match build_runner(envelope.code, envelope.options) {
            Ok(runner) => MontyGoRunnerResult::ok(runner),
            Err(error) => MontyGoRunnerResult::err(error),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_dump(
    runner: *const MontyGoRunner,
    out: *mut MontyGoBytes,
    error_out: *mut *mut MontyGoError,
) {
    if !error_out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *error_out = ptr::null_mut() };
    }
    let bytes = catch_bytes_result(error_out, || {
        if runner.is_null() {
            return Err(FfiError::Api("runner handle is null".to_owned()));
        }
        // SAFETY: caller passes a live runner handle.
        let runner = unsafe { &*runner };
        encode_state(&RunnerEnvelope {
            version: STATE_VERSION,
            code: runner.code.clone(),
            options: runner.options.clone(),
        })
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_type_check(
    runner: *const MontyGoRunner,
    prefix_ptr: *const u8,
    prefix_len: usize,
) -> *mut MontyGoError {
    catch_error_result(|| {
        if runner.is_null() {
            return error_ptr(FfiError::Api("runner handle is null".to_owned()));
        }
        // SAFETY: caller passes a live runner handle.
        let runner = unsafe { &*runner };
        // SAFETY: the caller keeps the optional prefix live for this call.
        let prefix = unsafe { slice_from_raw(prefix_ptr, prefix_len) };
        let prefix = if prefix.is_empty() {
            None
        } else {
            match decode_utf8(prefix, "type-check prefix") {
                Ok(prefix) => Some(prefix),
                Err(error) => return error_ptr(error),
            }
        };
        match type_check_runner(runner, prefix) {
            Ok(()) => ptr::null_mut(),
            Err(error) => error_ptr(error),
        }
    })
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_runner_start(
    runner: *const MontyGoRunner,
    options_ptr: *const u8,
    options_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        if runner.is_null() {
            return MontyGoOpResult::err(
                FfiError::Api("runner handle is null".to_owned()),
                None,
                &[],
            );
        }
        // SAFETY: caller passes a live runner handle.
        let runner = unsafe { &*runner };
        // SAFETY: the caller keeps the start-options buffer live for this call.
        let options = unsafe { slice_from_raw(options_ptr, options_len) };
        let options = match decode_wire(options) {
            Ok(options) => options,
            Err(error) => return MontyGoOpResult::err(error, None, &[]),
        };
        match start_runner(runner, options) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err((error, prints)) => MontyGoOpResult::err(error, None, &prints),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_new(
    options_ptr: *const u8,
    options_len: usize,
    out: *mut MontyGoReplResult,
) {
    let result = catch_repl_result(|| {
        // SAFETY: the caller keeps the REPL-options buffer live for this call.
        let bytes = unsafe { slice_from_raw(options_ptr, options_len) };
        let options: WireReplOptions = match decode_wire(bytes) {
            Ok(options) => options,
            Err(error) => return MontyGoReplResult::err(error),
        };
        if let Err(error) = ensure_version(options.version, "repl-options") {
            return MontyGoReplResult::err(error);
        }
        let pool = match default_pool() {
            Ok(pool) => pool,
            Err(error) => return MontyGoReplResult::err(error),
        };
        match new_idle_session(pool, options) {
            Ok(session) => MontyGoReplResult::ok(MontyGoRepl {
                inner: Some(session),
            }),
            Err(error) => MontyGoReplResult::err(error.into()),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_load(
    data_ptr: *const u8,
    data_len: usize,
    out: *mut MontyGoReplResult,
) {
    let result = catch_repl_result(|| {
        // SAFETY: the caller keeps the serialized REPL live for this call.
        let data = unsafe { slice_from_raw(data_ptr, data_len) };
        let envelope: ReplEnvelope = match decode_state(data) {
            Ok(envelope) => envelope,
            Err(error) => return MontyGoReplResult::err(error),
        };
        if let Err(error) = ensure_state_version(envelope.version, "REPL") {
            return MontyGoReplResult::err(error);
        }
        if let Err(error) = ensure_version(envelope.options.version, "repl-options") {
            return MontyGoReplResult::err(error);
        }
        let pool = match default_pool() {
            Ok(pool) => pool,
            Err(error) => return MontyGoReplResult::err(error),
        };
        match restore_idle_session(pool, envelope.options, envelope.script_name, envelope.state) {
            Ok(session) => MontyGoReplResult::ok(MontyGoRepl {
                inner: Some(session),
            }),
            Err(error) => MontyGoReplResult::err(error.into()),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_dump(
    repl: *mut MontyGoRepl,
    out: *mut MontyGoBytes,
    error_out: *mut *mut MontyGoError,
) {
    if !error_out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *error_out = ptr::null_mut() };
    }
    let bytes = catch_bytes_result(error_out, || {
        if repl.is_null() {
            return Err(FfiError::Api("REPL handle is null".to_owned()));
        }
        // SAFETY: caller passes an exclusively borrowed REPL handle.
        let repl = unsafe { &mut *repl };
        let session = repl
            .inner
            .as_ref()
            .ok_or_else(|| FfiError::Api("REPL handle is empty".to_owned()))?;
        encode_state(&ReplEnvelope {
            version: STATE_VERSION,
            state: session.checkpoint.clone(),
            options: session.options.clone(),
            script_name: session.script_name.clone(),
        })
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_repl_feed_start(
    repl: *mut MontyGoRepl,
    code_ptr: *const u8,
    code_len: usize,
    options_ptr: *const u8,
    options_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        if repl.is_null() {
            return MontyGoOpResult::err(
                FfiError::Api("REPL handle is null".to_owned()),
                None,
                &[],
            );
        }
        // SAFETY: caller passes an exclusively borrowed REPL handle.
        let repl = unsafe { &mut *repl };
        let Some(session) = repl.inner.take() else {
            return MontyGoOpResult::err(
                FfiError::Api("REPL handle is empty".to_owned()),
                None,
                &[],
            );
        };
        // SAFETY: the caller keeps the code buffer live for this call.
        let code = unsafe { slice_from_raw(code_ptr, code_len) };
        let code = match decode_utf8(code, "code") {
            Ok(code) => code,
            Err(error) => {
                return MontyGoOpResult::err(
                    error,
                    Some(Box::new(MontyGoRepl {
                        inner: Some(session),
                    })),
                    &[],
                );
            }
        };
        // SAFETY: the caller keeps the feed-options buffer live for this call.
        let options = unsafe { slice_from_raw(options_ptr, options_len) };
        let options = match decode_wire(options) {
            Ok(options) => options,
            Err(error) => {
                return MontyGoOpResult::err(
                    error,
                    Some(Box::new(MontyGoRepl {
                        inner: Some(session),
                    })),
                    &[],
                );
            }
        };
        match feed_repl(session, code, options) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err((error, repl, prints)) => MontyGoOpResult::err(error, repl, &prints),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_describe(
    progress: *const MontyGoProgress,
    out: *mut MontyGoBytes,
    error_out: *mut *mut MontyGoError,
) {
    if !error_out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *error_out = ptr::null_mut() };
    }
    let bytes = catch_bytes_result(error_out, || {
        if progress.is_null() {
            return Err(FfiError::Api("progress handle is null".to_owned()));
        }
        // SAFETY: caller passes a live progress handle.
        let progress = unsafe { &*progress };
        let progress = progress
            .inner
            .as_ref()
            .ok_or_else(|| FfiError::Api("progress handle is empty".to_owned()))?;
        rmp_serde::to_vec_named(&progress.describe())
            .map_err(|error| FfiError::Api(format!("failed to encode progress: {error}")))
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_dump(
    progress: *mut MontyGoProgress,
    out: *mut MontyGoBytes,
    error_out: *mut *mut MontyGoError,
) {
    if !error_out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *error_out = ptr::null_mut() };
    }
    let bytes = catch_bytes_result(error_out, || {
        if progress.is_null() {
            return Err(FfiError::Api("progress handle is null".to_owned()));
        }
        // SAFETY: caller passes an exclusively borrowed progress handle.
        let progress = unsafe { &mut *progress };
        let active = match progress.inner.as_mut() {
            Some(StoredProgress::Active(active)) => active,
            Some(StoredProgress::Complete(_)) => {
                return Err(FfiError::Api(
                    "completed progress cannot be dumped".to_owned(),
                ));
            }
            None => return Err(FfiError::Api("progress handle is empty".to_owned())),
        };
        let state = wait_for(active.checkout.dump()).map_err(FfiError::from)?;
        encode_state(&SnapshotEnvelope {
            version: STATE_VERSION,
            state,
            options: active.options.clone(),
            script_name: active.script_name.clone(),
            is_repl: active.is_repl,
            rollback: active.rollback.clone(),
        })
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = bytes };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_load(
    data_ptr: *const u8,
    data_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        // SAFETY: the caller keeps the serialized snapshot live for this call.
        let data = unsafe { slice_from_raw(data_ptr, data_len) };
        let envelope: SnapshotEnvelope = match decode_state(data) {
            Ok(envelope) => envelope,
            Err(error) => return MontyGoOpResult::err(error, None, &[]),
        };
        match restore_active(envelope) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err(error) => MontyGoOpResult::err(error, None, &[]),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_take_repl(
    progress: *mut MontyGoProgress,
    out: *mut MontyGoReplResult,
) {
    let result = catch_repl_result(|| {
        if progress.is_null() {
            return MontyGoReplResult::err(FfiError::Api("progress handle is null".to_owned()));
        }
        // SAFETY: caller passes an exclusively borrowed progress handle.
        let progress = unsafe { &mut *progress };
        let Some(progress) = progress.inner.take() else {
            return MontyGoReplResult::err(FfiError::Api("progress handle is empty".to_owned()));
        };
        match progress.into_repl() {
            Ok(repl) => MontyGoReplResult::ok(repl),
            Err(error) => MontyGoReplResult::err(error),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

fn take_active(progress: *mut MontyGoProgress) -> Result<ActiveProgress, FfiError> {
    if progress.is_null() {
        return Err(FfiError::Api("progress handle is null".to_owned()));
    }
    // SAFETY: caller passes an exclusively borrowed progress handle.
    let progress = unsafe { &mut *progress };
    match progress.inner.take() {
        Some(StoredProgress::Active(active)) => Ok(active),
        Some(StoredProgress::Complete(_)) => {
            Err(FfiError::Api("execution is already complete".to_owned()))
        }
        None => Err(FfiError::Api("progress handle is empty".to_owned())),
    }
}

fn invalid_resume(active: ActiveProgress, error: FfiError) -> MontyGoOpResult {
    let repl = if active.is_repl {
        active.rollback.clone().and_then(|rollback| {
            recover_repl(
                active.pool,
                active.options,
                active.script_name,
                active.checkout,
                rollback,
                None,
            )
        })
    } else {
        None
    };
    MontyGoOpResult::err(error, repl, &[])
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_resume_call(
    progress: *mut MontyGoProgress,
    result_ptr: *const u8,
    result_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        let active = match take_active(progress) {
            Ok(active) => active,
            Err(error) => return MontyGoOpResult::err(error, None, &[]),
        };
        if !matches!(
            active.event,
            TurnEvent::FunctionCall { .. } | TurnEvent::OsCall { .. }
        ) {
            return invalid_resume(
                active,
                FfiError::Api("progress is not a call snapshot".to_owned()),
            );
        }
        // SAFETY: the caller keeps the call-result buffer live for this call.
        let bytes = unsafe { slice_from_raw(result_ptr, result_len) };
        let result: WireCallResult = match decode_wire(bytes) {
            Ok(result) => result,
            Err(error) => return invalid_resume(active, error),
        };
        let value = match decode_call_result(result) {
            Ok(value) => value,
            Err(error) => return invalid_resume(active, error),
        };
        match advance_progress(active, |checkout, prints| {
            wait_for(checkout.resume(
                value,
                &mut on_print_sync(|stream, text| collect_print(prints, stream, text)),
            ))
        }) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err((error, repl, prints)) => MontyGoOpResult::err(error, repl, &prints),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_resume_lookup(
    progress: *mut MontyGoProgress,
    result_ptr: *const u8,
    result_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        let active = match take_active(progress) {
            Ok(active) => active,
            Err(error) => return MontyGoOpResult::err(error, None, &[]),
        };
        if !matches!(active.event, TurnEvent::NameLookup { .. }) {
            return invalid_resume(
                active,
                FfiError::Api("progress is not a name lookup".to_owned()),
            );
        }
        // SAFETY: the caller keeps the lookup-result buffer live for this call.
        let bytes = unsafe { slice_from_raw(result_ptr, result_len) };
        let result: WireLookupResult = match decode_wire(bytes) {
            Ok(result) => result,
            Err(error) => return invalid_resume(active, error),
        };
        let value = match decode_lookup_result(result) {
            Ok(value) => value,
            Err(error) => return invalid_resume(active, error),
        };
        match advance_progress(active, |checkout, prints| {
            wait_for(checkout.resume_name_lookup(
                value,
                &mut on_print_sync(|stream, text| collect_print(prints, stream, text)),
            ))
        }) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err((error, repl, prints)) => MontyGoOpResult::err(error, repl, &prints),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[unsafe(no_mangle)]
pub extern "C" fn monty_go_progress_resume_futures(
    progress: *mut MontyGoProgress,
    results_ptr: *const u8,
    results_len: usize,
    out: *mut MontyGoOpResult,
) {
    let result = catch_op_result(|| {
        let active = match take_active(progress) {
            Ok(active) => active,
            Err(error) => return MontyGoOpResult::err(error, None, &[]),
        };
        if !matches!(active.event, TurnEvent::ResolveFutures { .. }) {
            return invalid_resume(
                active,
                FfiError::Api("progress is not a future snapshot".to_owned()),
            );
        }
        // SAFETY: the caller keeps the future-results buffer live for this call.
        let bytes = unsafe { slice_from_raw(results_ptr, results_len) };
        let results: WireFutureResults = match decode_wire(bytes) {
            Ok(results) => results,
            Err(error) => return invalid_resume(active, error),
        };
        let values = match decode_future_results(results) {
            Ok(values) => values,
            Err(error) => return invalid_resume(active, error),
        };
        match advance_progress(active, |checkout, prints| {
            wait_for(checkout.resume_futures(
                values,
                &mut on_print_sync(|stream, text| collect_print(prints, stream, text)),
            ))
        }) {
            Ok((progress, prints)) => MontyGoOpResult::ok(progress, &prints),
            Err((error, repl, prints)) => MontyGoOpResult::err(error, repl, &prints),
        }
    });
    if !out.is_null() {
        // SAFETY: caller owns the out pointer.
        unsafe { *out = result };
    }
}

#[test]
fn malformed_host_responses_are_rejected() {
    assert!(
        decode_lookup_result(WireLookupResult {
            kind: WIRE_LOOKUP_RESULT_EXCEPTION,
            exc_type: "UnknownHostError".to_owned(),
            ..WireLookupResult::default()
        })
        .is_err()
    );
    assert!(
        decode_call_result(WireCallResult {
            kind: wire::WIRE_CALL_RESULT_MODULE_FILE,
            ..WireCallResult::default()
        })
        .is_err()
    );
}

#[test]
fn no_stdout_has_no_ffi_buffer_to_free() {
    let buffer = encode_prints(&[]);
    assert!(buffer.ptr.is_null());
    assert_eq!(buffer.len, 0);
}

#[cfg(all(test, unix))]
#[test]
fn tokio_child_exit_handler_uses_the_go_signal_stack() {
    // Exercise the same lazy registration as Tokio's Unix process reaper.
    // Recent Linux kernels may instead use pidfds, so request it explicitly.
    let rt = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap();
    let _guard = rt.enter();
    let _listener = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::child()).unwrap();
    let mut action = mem::MaybeUninit::<libc::sigaction>::uninit();
    // SAFETY: a null new action queries the current disposition. The output
    // points to a writable sigaction and is initialized on success.
    let rc = unsafe { libc::sigaction(libc::SIGCHLD, ptr::null(), action.as_mut_ptr()) };
    assert_eq!(rc, 0, "{}", std::io::Error::last_os_error());
    // SAFETY: sigaction succeeded and initialized the output above.
    let flags = unsafe { action.assume_init() }.sa_flags;
    assert_ne!(
        flags & libc::SA_ONSTACK,
        0,
        "SIGCHLD would run on a Go goroutine stack"
    );
}

package monty

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// Compare the actual Go host and child to Monty's native start/resume API.
// The Rust reference program reads only the pinned upstream fixtures.
func TestMontyTracebacks(t *testing.T) {
	path := os.Getenv("GOMONTY_TEST_MONTY_TRACES")
	if path == "" {
		t.Skip("make check-monty supplies reference traces from the pinned interpreter")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct{ Name, Source, Traceback string }
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no reference tracebacks")
	}
	for _, test := range fixtures {
		t.Run(test.Name, func(t *testing.T) {
			runner, err := New(test.Source, CompileOptions{ScriptName: test.Name})
			if err == nil {
				defer runner.Close()
				_, err = runner.Run(t.Context(), RunOptions{Limits: &ResourceLimits{
					MaxDuration:       5 * time.Second,
					MaxMemory:         256 << 20,
					MaxRecursionDepth: 50,
					MaxTotalSleep:     time.Second,
				}})
			}
			trace, ok := err.(interface{ TracebackString() string })
			if !ok {
				t.Fatalf("expected Monty traceback, got %v", err)
			}
			if got := trace.TracebackString(); got != test.Traceback {
				t.Fatalf("got:\n%s\nwant:\n%s", got, test.Traceback)
			}
		})
	}
	t.Logf("compared %d upstream tracebacks", len(fixtures))
}

func TestResumeNotFound(t *testing.T) {
	runner, err := New("missing()", CompileOptions{ScriptName: "demo.py"})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	step, err := runner.Start(t.Context(), StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call, ok := step.(*Snapshot)
	if !ok || call.FunctionName != "missing" || call.Position.Filename != "demo.py" {
		t.Fatalf("unexpected call: %+v", step)
	}
	defer call.Close()
	_, err = call.ResumeNotFound(t.Context())
	if err == nil || err.Error() != "NameError: name 'missing' is not defined" {
		t.Fatalf("missing name returned %v", err)
	}
}

func TestRunnerTracebackFilenamesAndMissingFunctions(t *testing.T) {
	for _, test := range []struct {
		code      string
		wantError string
		files     []string
	}{
		{"1 / 0", "ZeroDivisionError: division by zero", []string{"application.py"}},
		{"def f():\n    missing(123)\nf()", "NameError: name 'missing' is not defined", []string{"application.py", "application.py"}},
		{`eval("1 / 0")`, "ZeroDivisionError: division by zero", []string{"application.py", "<string>"}},
	} {
		t.Run(test.code, func(t *testing.T) {
			runner, err := New(test.code, CompileOptions{ScriptName: "application.py"})
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			_, err = runner.Run(t.Context(), RunOptions{})
			var runtimeErr *RuntimeError
			if !errors.As(err, &runtimeErr) || err.Error() != test.wantError {
				t.Fatalf("runtime error = %v, want %s", err, test.wantError)
			}
			trace := runtimeErr.TracebackString()
			if len(runtimeErr.Frames) != len(test.files) {
				t.Fatalf("wrong frame count in %s", trace)
			}
			for i, file := range test.files {
				if runtimeErr.Frames[i].Filename != file || !strings.Contains(trace, `File "`+file+`"`) {
					t.Fatalf("frame %d should reference %q in both views, got %+v and %s", i, file, runtimeErr.Frames[i], trace)
				}
			}
		})
	}
}

func TestReplKeepsDistinctFeedFilenames(t *testing.T) {
	r, err := NewRepl(ReplOptions{ScriptName: "application.py"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.FeedRun(t.Context(), "def broken():\n    return 1 / 0", FeedOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err = r.FeedRun(t.Context(), "broken()", FeedOptions{})
	var runtimeErr *RuntimeError
	if !errors.As(err, &runtimeErr) || len(runtimeErr.Frames) != 2 || runtimeErr.Frames[0].Filename != "<python-input-1>" || runtimeErr.Frames[1].Filename != "<python-input-0>" {
		t.Fatalf("REPL feed names lost: %+v / %v", runtimeErr, err)
	}
}

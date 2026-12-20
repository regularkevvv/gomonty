package monty

import (
	"context"
	"errors"
	"testing"
)

func TestImportModuleSource(t *testing.T) {
	file := ModuleFile{Path: "/app/answer.py", Source: "count = 40"}
	r, err := New("import answer\nanswer.count + 2", CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	v, err := r.Run(t.Context(), RunOptions{
		WorkingDirectory: "/app",
		OS: func(_ context.Context, call OSCall) (Result, error) {
			if call.Function != OSImport || call.Args[0].Raw() != "answer" {
				t.Fatalf("unexpected request: %+v", call)
			}
			if dirs, ok := call.Args[1].Raw().([]Value); !ok || len(dirs) != 1 || dirs[0].Raw() != "/app" {
				t.Fatalf("search path: %v", call.Args)
			}
			return ReturnModuleFile(file), nil
		},
	})
	if err != nil || v.Raw() != int64(42) {
		t.Fatalf("module source = %v, %v", v, err)
	}
	progress, err := r.Start(t.Context(), StartOptions{WorkingDirectory: "/app"})
	if err != nil {
		t.Fatal(err)
	}
	s := progress.(*Snapshot)
	defer s.Close()
	done, err := s.ResumeModuleFile(t.Context(), file)
	if err != nil || done.(*Complete).Output.Raw() != int64(42) {
		t.Fatalf("resume import = %v, %v", done, err)
	}
}

func TestModuleFileRequiresImport(t *testing.T) {
	r, err := New("external()", CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p, err := r.Start(t.Context(), StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := p.(*Snapshot)
	defer s.Close()
	if _, err = s.ResumeModuleFile(t.Context(), ModuleFile{Path: "/x.py", Source: "x=7"}); !errors.Is(err, errModuleFile) {
		t.Fatalf("unexpected file answer: %v", err)
	}
	if _, err = s.ResumeReturn(t.Context(), Int(1)); err != nil {
		t.Fatal(err)
	}
	_, err = r.Run(t.Context(), RunOptions{Functions: map[string]ExternalFunction{
		"external": func(context.Context, Call) (Result, error) { return ReturnModuleFile(ModuleFile{}), nil },
	}})
	if !errors.Is(err, errModuleFile) {
		t.Fatalf("invalid external result = %v", err)
	}
}

func TestReplTypedVirtualImport(t *testing.T) {
	s, err := NewRepl(ReplOptions{TypeCheck: true, TypeCheckFormat: "concise"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opts := FeedOptions{
		WorkingDirectory: "/app",
		OS: func(_ context.Context, c OSCall) (Result, error) {
			if c.Function == OSImportStubs && len(c.Args) == 1 {
				names, ok := c.Args[0].Raw().([]Value)
				if !ok || len(names) != 1 || names[0].Raw() != "answer" {
					t.Fatalf("unexpected stub request: %v", c.Args)
				}
				return Return(DictValue(Dict{{Key: String("answer"), Value: String("count: int")}})), nil
			}
			if c.Function == OSImport && len(c.Args) == 2 && c.Args[0].Raw() == "answer" {
				return ReturnModuleFile(ModuleFile{Path: "/app/answer.py", Source: "count = 40"}), nil
			}
			t.Fatalf("unexpected request: %+v", c)
			return NotHandled(), nil
		},
	}
	v, err := s.FeedRun(t.Context(), "import answer\nx: int = answer.count + 2\nx", opts)
	if err != nil || v.Raw() != int64(42) {
		t.Fatalf("typed import = %v, %v", v, err)
	}
	var typing *TypingError
	if _, err = s.FeedRun(t.Context(), "wrong: str = answer.count", opts); !errors.As(err, &typing) {
		t.Fatalf("expected a typing error, got %v", err)
	}
	if v, err = s.FeedRun(t.Context(), "x", opts); err != nil || v.Raw() != int64(42) {
		t.Fatalf("after type error = %v, %v", v, err)
	}
}

func TestReplWorkingDirectory(t *testing.T) {
	s, err := NewRepl(ReplOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, test := range []struct{ dir, want string }{
		{"", "/"}, {"/app", "/app"}, {"", "/app"}, {"relative", ""}, {"", "/app"}, {"/other", "/other"},
	} {
		v, err := s.FeedRun(t.Context(), "import os\nos.getcwd()", FeedOptions{WorkingDirectory: test.dir})
		if test.want == "" {
			if err == nil {
				t.Fatalf("invalid directory %q accepted", test.dir)
			}
		} else if err != nil || v.Raw() != test.want {
			t.Fatalf("start in %q: got %v, %v, want %q", test.dir, v, err, test.want)
		}
	}
}

func TestNamedZoneWithWorkerClock(t *testing.T) {
	s, err := NewRepl(ReplOptions{TimeZone: "Asia/Kathmandu", UseSystemClock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	value, err := s.FeedRun(t.Context(), "import time\nfrom datetime import datetime\nassert datetime.now().year >= 2000\ntime.timezone", FeedOptions{
		OS: func(context.Context, OSCall) (Result, error) {
			t.Fatal("worker clock delegated to the host")
			return Result{}, nil
		},
	})
	if err != nil || value.Raw() != int64(-20700) {
		t.Fatalf("zone offset = %v, %v", value, err)
	}
}

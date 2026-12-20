// Package montytest runs pinned Monty fixtures against GoMonty's public API.
// The fixtures run inside a production worker with finite resource limits.
package montytest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/regularkevvv/gomonty"
	"github.com/regularkevvv/gomonty/vfs"
)

type fixture struct {
	Name, Source, Kind, Expected string
	Zone, Boundary               string
	External, Mount              bool
	GC                           int
}

const memoryLimit = 256 << 20

func TestMontyFixtures(t *testing.T) {
	path := os.Getenv("GOMONTY_TEST_FIXTURES")
	if path == "" {
		t.Skip("make check-monty supplies reviewed upstream fixtures")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixture
	if err = json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no fixture cases")
	}
	for _, tc := range cases {
		group := tc.Kind
		if tc.Boundary != "" {
			group = "production/" + tc.Boundary
		}
		t.Run(group+"/"+tc.Name, func(t *testing.T) {
			v, err := execute(t.Context(), tc)
			if tc.Boundary != "" {
				checkBoundary(t, tc.Boundary, err)
				return
			}
			switch tc.Kind {
			case "traceback":
				tracer, ok := err.(interface{ TracebackString() string })
				if !ok {
					t.Fatalf("expected traceback, got %v", err)
				}
				if got := strings.TrimSuffix(tracer.TracebackString(), "\n"); got != tc.Expected {
					t.Fatalf("got %q, want %q", got, tc.Expected)
				}
			case "Raise":
				if err == nil || err.Error() != tc.Expected {
					t.Fatalf("got %v, want %s", err, tc.Expected)
				}
			case "execute", "ref-counts":
				// Internal heap counts aren't exposed by the production worker.
				if err != nil {
					t.Fatal(err)
				}
			case "Return", "Return.str":
				if err != nil {
					t.Fatal(err)
				}
				if got := render(v); got != tc.Expected {
					t.Fatalf("got %q, want %q", got, tc.Expected)
				}
			default:
				t.Fatalf("unknown fixture mode %q", tc.Kind)
			}
		})
	}
}

func execute(ctx context.Context, tc fixture) (monty.Value, error) {
	r, err := monty.New(tc.Source, monty.CompileOptions{ScriptName: tc.Name, TimeZone: tc.Zone, UseSystemClock: tc.Zone != ""})
	if err != nil {
		return monty.Value{}, err
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	opts := monty.RunOptions{Limits: &monty.ResourceLimits{MaxDuration: 5 * time.Second, MaxMemory: memoryLimit, MaxTotalSleep: 2 * time.Second, MaxRecursionDepth: 50, GCInterval: tc.GC}}
	switch {
	case tc.Mount:
		opts.WorkingDirectory = "/mnt"
		opts.Lookup = func(_ context.Context, q monty.NameLookup) (monty.Result, error) {
			if q.VariableName == "root" && q.ObjectID == "" {
				return monty.Return(monty.PathValue("/mnt")), nil
			}
			return monty.NotHandled(), nil
		}
		opts.OS = mountedFiles()
	case tc.External:
		configureHost(&opts)
	case tc.Name == "datetime__utc_iso.py":
		opts.OS = vfs.Handler(vfs.NewMemoryFS(), nil)
	}
	return r.Run(ctx, opts)
}

func checkBoundary(t *testing.T, boundary string, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a production runtime limit, review this upstream case")
	}
	var want string
	switch boundary {
	case "gc":
		want = "ModuleNotFoundError: No module named 'gc'"
	case "recursion":
		want = "AttributeError: module 'sys' has no attribute 'setrecursionlimit'"
	case "list-sync":
		want = "AttributeError: type object 'list' has no attribute '_sync'"
	case "memory":
		const format = "MemoryError: memory limit exceeded: %d bytes > %d bytes"
		var requested, limit uint64
		if n, _ := fmt.Sscanf(err.Error(), format, &requested, &limit); n != 2 || limit != memoryLimit || requested <= limit {
			t.Fatalf("expected the worker memory guard, got %v", err)
		}
		want = fmt.Sprintf(format, requested, limit)
	default:
		t.Fatalf("unknown boundary %q", boundary)
	}
	if err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

// The Return fixtures include Python booleans, integral floats and cyclic
// lists and dictionaries. Compare their actual Go children and cycle markers.
func render(v monty.Value) string {
	switch x := v.Raw().(type) {
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%.1f", x)
		}
	case []monty.Value:
		parts := make([]string, len(x))
		for i, child := range x {
			parts[i] = render(child)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case monty.Dict:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = "'" + p.Key.String() + "': " + render(p.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return v.String()
}

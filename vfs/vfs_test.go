package vfs

import (
	"context"
	"testing"
	"time"

	"github.com/regularkevvv/gomonty"
)

type fixedClock struct{ value time.Time }

func (clock fixedClock) Now() time.Time { return clock.value }

func TestTextAndBinaryWriteCounts(t *testing.T) {
	for _, optimized := range []bool{false, true} {
		fs := NewMemoryFS()
		var backend FileSystem = fs
		if !optimized {
			backend = struct{ FileSystem }{fs}
		}
		handler := Handler(backend, nil)
		for _, tc := range []struct {
			op   monty.OSFunction
			data monty.Value
			want int64
		}{
			{monty.OSPathWriteText, monty.String("aβ🙂"), 3},
			{monty.OSPathAppendText, monty.String("🙂"), 1},
			{monty.OSPathWriteBytes, monty.Bytes([]byte("aβ🙂")), 7},
			{monty.OSPathAppendBytes, monty.Bytes([]byte("🙂")), 4},
		} {
			r, err := handler(t.Context(), monty.OSCall{Function: tc.op, Args: []monty.Value{monty.PathValue("/utf8"), tc.data}})
			if err != nil || r.Value().Raw() != tc.want {
				t.Fatalf("%s (optimized %v) = %v, %v", tc.op, optimized, r, err)
			}
		}
		got, err := fs.ReadText("/utf8")
		if err != nil || got != "aβ🙂🙂" {
			t.Fatalf("file = %q, %v", got, err)
		}
	}
}

func TestMemoryFSRenameReplacement(t *testing.T) {
	fs := NewMemoryFS()
	fs.AddText("/src/value", "new")
	fs.AddText("/dst/value", "old")
	for _, target := range []string{"/dst", "/src/child", "/dst/value", "/"} {
		if err := fs.Rename("/src", target); err == nil {
			t.Fatalf("renamed directory to %q", target)
		}
	}
	if err := fs.Rename("/src/value", "/dst/value"); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.ReadText("/dst/value"); err != nil || got != "new" {
		t.Fatalf("replacement = %q, %v", got, err)
	}
	if err := fs.Rename("/dst", "/src"); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.ReadText("/src/value"); err != nil || got != "new" {
		t.Fatalf("moved = %q, %v", got, err)
	}
	if err := fs.Mkdir("/src/value/child/more", true, true); err == nil {
		t.Fatal("mkdir created directories inside a file")
	}
}

func TestVirtualPathAndDecodeErrors(t *testing.T) {
	fs := NewMemoryFS()
	handler := Handler(fs, nil)
	for _, tc := range []struct {
		bytes      []byte
		kind, want string
	}{
		{nil, "FileNotFoundError", "[Errno 2] No such file or directory: '/bad'"},
		{[]byte("β\xff"), "UnicodeDecodeError", "'utf-8' codec can't decode byte 0xff in position 2: invalid start byte"},
		{[]byte("a\xe2!"), "UnicodeDecodeError", "'utf-8' codec can't decode byte 0xe2 in position 1: invalid continuation byte"},
		{[]byte("a\xe2\x82"), "UnicodeDecodeError", "'utf-8' codec can't decode bytes in position 1-2: unexpected end of data"},
	} {
		if tc.bytes != nil {
			fs.AddBytes("/bad", tc.bytes)
		}
		r, err := handler(t.Context(), monty.OSCall{Function: monty.OSPathReadText, Args: []monty.Value{monty.PathValue("/bad")}})
		ex, ok := r.Raised()
		if err != nil || !ok || ex.Type != tc.kind || ex.Arg == nil || *ex.Arg != tc.want {
			t.Fatalf("error for %x = %v, %v", tc.bytes, ex, err)
		}
	}
}

func TestMemoryFSReadWriteRename(t *testing.T) {
	fileSystem := NewMemoryFS()
	fileSystem.AddText("/config.txt", "alpha")

	text, err := fileSystem.ReadText("/config.txt")
	if err != nil {
		t.Fatalf("ReadText: %v", err)
	}
	if text != "alpha" {
		t.Fatalf("unexpected text %q", text)
	}

	if err := fileSystem.Mkdir("/data", false, false); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := fileSystem.WriteText("/data/output.txt", "beta"); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if err := fileSystem.Rename("/data/output.txt", "/data/result.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	entries, err := fileSystem.Iterdir("/data")
	if err != nil {
		t.Fatalf("Iterdir: %v", err)
	}
	if len(entries) != 1 || entries[0] != "/data/result.txt" {
		t.Fatalf("unexpected entries: %#v", entries)
	}
}

func TestHandlerEnvironmentAndErrorMapping(t *testing.T) {
	fileSystem := NewMemoryFS()
	fileSystem.AddText("/note.txt", "hello")

	handler := Handler(fileSystem, MapEnvironment{
		"HOME": "/sandbox",
	})

	getenvResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSGetenv,
		Args: []monty.Value{
			monty.String("HOME"),
		},
	})
	if err != nil {
		t.Fatalf("getenv handler: %v", err)
	}
	if getenvResult.Value().Raw().(string) != "/sandbox" {
		t.Fatalf("unexpected getenv value: %#v", getenvResult.Value())
	}

	statResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSPathStat,
		Args: []monty.Value{
			monty.PathValue(monty.Path("/note.txt")),
		},
	})
	if err != nil {
		t.Fatalf("stat handler: %v", err)
	}
	if _, ok := statResult.Value().StatResult(); !ok {
		t.Fatalf("expected stat result, got %#v", statResult.Value())
	}

	missingResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSPathReadText,
		Args: []monty.Value{
			monty.PathValue(monty.Path("/missing.txt")),
		},
	})
	if err != nil {
		t.Fatalf("missing read handler: %v", err)
	}
	exception, ok := missingResult.Raised()
	if !ok {
		t.Fatalf("expected exception result, got %#v", missingResult)
	}
	if exception.Type != "FileNotFoundError" {
		t.Fatalf("unexpected exception type %q", exception.Type)
	}
}

func TestHandlerLatestMontyCapabilitiesStayAbstract(t *testing.T) {
	fileSystem := NewMemoryFS()
	fileSystem.AddText("/note.txt", "a")
	// Hide MemoryFS's optional append methods to prove the generic fallback.
	baseOnly := struct{ FileSystem }{FileSystem: fileSystem}
	clock := fixedClock{value: time.Date(2026, time.August, 1, 12, 34, 56, 123_456_000, time.UTC)}
	handler := HandlerWithClock(baseOnly, nil, clock)

	appendResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSPathAppendText,
		Args: []monty.Value{
			monty.PathValue("/note.txt"),
			monty.String("bc"),
		},
	})
	if err != nil {
		t.Fatalf("append handler: %v", err)
	}
	if got := appendResult.Value().Raw(); got != int64(2) {
		t.Fatalf("append result = %#v, want 2", got)
	}
	if got, err := fileSystem.ReadText("/note.txt"); err != nil || got != "abc" {
		t.Fatalf("appended content = %q, %v", got, err)
	}

	openResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSOpen,
		Args: []monty.Value{
			monty.PathValue("/note.txt"),
			monty.String("w"),
		},
	})
	if err != nil {
		t.Fatalf("open handler: %v", err)
	}
	file, ok := openResult.Value().FileHandle()
	if !ok || file.Path != "/note.txt" || file.Mode != "w" {
		t.Fatalf("open result = %#v, %v", file, ok)
	}
	if got, err := fileSystem.ReadText("/note.txt"); err != nil || got != "" {
		t.Fatalf("open(w) did not truncate: %q, %v", got, err)
	}

	todayResult, err := handler(context.Background(), monty.OSCall{Function: monty.OSDateToday})
	if err != nil {
		t.Fatalf("date.today handler: %v", err)
	}
	today, ok := todayResult.Value().Date()
	if !ok || today != (monty.Date{Year: 2026, Month: 8, Day: 1}) {
		t.Fatalf("date.today result = %#v, %v", today, ok)
	}

	nowResult, err := handler(context.Background(), monty.OSCall{
		Function: monty.OSDateTimeNow,
		Args:     []monty.Value{monty.None()},
	})
	if err != nil {
		t.Fatalf("datetime.now handler: %v", err)
	}
	now, ok := nowResult.Value().DateTime()
	if !ok || now.Year != 2026 || now.Month != 8 || now.Day != 1 || now.Microsecond != 123_456 {
		t.Fatalf("datetime.now result = %#v, %v", now, ok)
	}
}

func TestExclusiveCreationAndWriteBounds(t *testing.T) {
	fs := NewMemoryFS()
	handle := Handler(fs, nil)
	create := monty.OSCall{Function: monty.OSPathCreateExclusive, Args: []monty.Value{monty.PathValue("/test"), monty.String("wb+")},
		Kwargs: monty.Dict{{Key: monty.String("permissions"), Value: monty.Int(0o600)}}}
	result, err := handle(t.Context(), create)
	if err != nil || result.Value().Kind() != "file_handle" {
		t.Fatalf("create = %#v %v", result, err)
	}
	if _, err := fs.WriteBytesAt("/test", 0, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	result, err = handle(t.Context(), create)
	if exc, ok := result.Raised(); err != nil || !ok || exc.Type != "FileExistsError" {
		t.Fatalf("duplicate create = %#v %v", result, err)
	}
	for _, offset := range []int64{-1, 4, 1 << 62} {
		if _, err := fs.WriteBytesAt("/test", offset, []byte("bad")); err == nil {
			t.Fatalf("accepted offset %d", offset)
		}
	}
	stat, err := fs.Stat("/test")
	if err != nil || stat.Size != 3 || stat.Mode&0o777 != 0o600 {
		t.Fatalf("stat = %#v %v", stat, err)
	}
	if err := fs.CreateExclusive("/other", 0o777); err == nil {
		t.Fatal("accepted executable permissions")
	}
	if exists, _ := fs.Exists("/other"); exists {
		t.Fatal("created file with invalid permissions")
	}
}

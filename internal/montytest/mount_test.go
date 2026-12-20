package montytest

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"

	"github.com/regularkevvv/gomonty"
	"github.com/regularkevvv/gomonty/vfs"
)

// Mirror monty-datatest's /mnt in memory. No fixture receives host disk access.
func mountedFiles() monty.OSHandler {
	files := vfs.NewMemoryFS()
	files.AddText("/mnt/hello.txt", "hello world\n")
	files.AddText("/mnt/empty.txt", "")
	files.AddText("/mnt/subdir/nested.txt", "nested content")
	files.AddText("/mnt/subdir/deep/file.txt", "deep file")
	files.AddText("/mnt/readonly.txt", "readonly content")
	files.AddBytes("/mnt/data.bin", []byte{0, 1, 2, 3})
	fallback := vfs.Handler(files, nil)
	return func(ctx context.Context, c monty.OSCall) (monty.Result, error) {
		if c.Function != monty.OSImport || len(c.Args) != 2 {
			return fallback(ctx, c)
		}
		// Only this test host opts into serving source files. A package's
		// __init__.py takes precedence over a module with the same name.
		module := c.Args[0].String()
		leaf := module[strings.LastIndexByte(module, '.')+1:]
		for _, dir := range c.Args[1].Raw().([]monty.Value) {
			base := path.Join(dir.String(), leaf)
			for _, filename := range []string{path.Join(base, "__init__.py"), base + ".py"} {
				source, err := files.ReadText(filename)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return monty.Result{}, err
				}
				return monty.ReturnModuleFile(monty.ModuleFile{Path: filename, Source: source}), nil
			}
		}
		return monty.NotHandled(), nil
	}
}

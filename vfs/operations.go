package vfs

import (
	"context"
	"errors"
	stdfs "io/fs"
	"math"
	"path"
	"syscall"
	"time"

	"github.com/regularkevvv/gomonty"
)

// PositionalFileSystem supports binary writes at an existing offset.
type PositionalFileSystem interface {
	WriteBytesAt(name string, offset int64, data []byte) (int, error)
}

// ExclusiveFileSystem creates an empty file atomically, failing if it exists.
type ExclusiveFileSystem interface {
	CreateExclusive(name string, permissions uint32) error
}

func writeBytesAt(fs FileSystem, call monty.OSCall) (monty.Result, error) {
	writer, ok := fs.(PositionalFileSystem)
	if !ok {
		return monty.NotHandled(), nil
	}
	name, err := pathArg(call.Args, 0)
	if err != nil {
		return monty.Raise(mapError(err)), nil
	}
	data, err := bytesArg(call.Args, 2)
	if err != nil {
		return monty.Raise(mapError(err)), nil
	}
	offset, ok := call.Args[1].Raw().(int64)
	if !ok || offset < 0 || offset > math.MaxInt64-int64(len(data)) {
		return monty.Raise(mapError(errors.New("invalid write range"))), nil
	}
	n, err := writer.WriteBytesAt(name, offset, data)
	if err != nil {
		return monty.Raise(mapError(err)), nil
	}
	return monty.Return(monty.Int(int64(n))), nil
}

func createExclusive(fs FileSystem, name, mode string, kwargs monty.Dict) (monty.Result, error) {
	creator, ok := fs.(ExclusiveFileSystem)
	if !ok {
		return monty.NotHandled(), nil
	}
	switch mode {
	case "r", "rb", "w", "wb", "a", "ab", "wb+":
	default:
		return monty.Raise(mapError(errors.New("unsupported exclusive open mode"))), nil
	}
	permissions := int64(-1)
	for _, pair := range kwargs {
		if pair.Key.Raw() == "permissions" {
			if p, ok := pair.Value.Raw().(int64); ok {
				permissions = p
			}
		}
	}
	if permissions < 0 || permissions & ^int64(0o666) != 0 {
		return monty.Raise(mapError(errors.New("invalid file permissions"))), nil
	}
	if err := creator.CreateExclusive(name, uint32(permissions)); err != nil {
		return monty.Raise(mapError(err)), nil
	}
	return monty.Return(monty.FileHandleValue(monty.FileHandle{Path: monty.Path(name), Mode: mode})), nil
}

// WriteBytesAt overwrites or extends a regular file. Like Monty's own
// filesystem, it rejects writes starting beyond EOF before allocating.
func (fs *MemoryFS) WriteBytesAt(name string, offset int64, data []byte) (int, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	file, err := fs.requireFile(normalizePath(name))
	if err != nil {
		return 0, err
	}
	if file.kind != entryKindFile {
		return 0, &stdfs.PathError{Op: "write", Path: name, Err: stdfs.ErrInvalid}
	}
	if offset < 0 || offset > int64(math.MaxInt-len(data)) || (len(data) != 0 && offset > int64(len(file.data))) {
		return 0, &stdfs.PathError{Op: "write", Path: name, Err: stdfs.ErrInvalid}
	}
	if len(data) == 0 {
		return 0, nil
	}
	n := copy(file.data[int(offset):], data)
	file.data = append(file.data, data[n:]...)
	file.stat = FileStat(int64(len(file.data)), file.stat.Mode, time.Now())
	return len(data), nil
}

// CreateExclusive refuses to replace any existing path, including a symlink.
func (fs *MemoryFS) CreateExclusive(name string, permissions uint32) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if permissions & ^uint32(0o666) != 0 {
		return stdfs.ErrInvalid
	}
	if fs.entries[normalizePath(name)] != nil {
		return &stdfs.PathError{Op: "create", Path: name, Err: stdfs.ErrExist}
	}
	_, err := fs.writeLocked(name, nil, int64(permissions))
	return err
}

// Monty performs glob selection itself. Return the bounded tree rooted at
// the requested path and only ask the supplied filesystem about its children.
func scan(ctx context.Context, fs FileSystem, call monty.OSCall) (monty.Result, error) {
	root, err := pathArg(call.Args, 0)
	if err != nil {
		return monty.Raise(mapError(err)), nil
	}
	follow, err := boolKwarg(call.Kwargs, "follow_symlinks", false)
	if err != nil {
		return monty.Raise(mapError(err)), nil
	}
	depth := int64(math.MaxUint32)
	for _, pair := range call.Kwargs {
		if pair.Key.Raw() == "max_depth" && pair.Value.Kind() != "none" {
			n, ok := pair.Value.Raw().(int64)
			if !ok || n < 0 || n > math.MaxUint32 {
				return monty.Raise(mapError(stdfs.ErrInvalid)), nil
			}
			depth = n
		}
	}
	entries := []monty.Value{}
	ancestors := map[string]bool{}
	var visit func(string, string, int64) error
	visit = func(name, relative string, left int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		link, err := fs.IsSymlink(name)
		if err != nil {
			return err
		}
		if link {
			name, err = fs.Resolve(name)
			if err != nil {
				return err
			}
		}
		dir, err := fs.IsDir(name)
		if err != nil {
			return err
		}
		file, err := fs.IsFile(name)
		if err != nil {
			return err
		}
		if relative == "" && !dir && !file && !link {
			return &stdfs.PathError{Op: "scan", Path: name, Err: stdfs.ErrNotExist}
		}
		entries = append(entries, monty.TupleValue(monty.String(relative), monty.Bool(dir), monty.Bool(file), monty.Bool(link)))
		if !dir || left == 0 || (link && !follow && relative != "") {
			return nil
		}
		if ancestors[name] {
			return syscall.ELOOP
		}
		ancestors[name] = true
		defer delete(ancestors, name)
		children, err := fs.Iterdir(name)
		if err != nil {
			return err
		}
		for _, child := range children {
			base := path.Base(child)
			if base == "." || base == ".." || base == "/" {
				return stdfs.ErrInvalid
			}
			if err := visit(path.Join(name, base), path.Join(relative, base), left-1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(root, "", depth); err != nil {
		return monty.Raise(mapError(err)), nil
	}
	return monty.Return(monty.List(entries...)), nil
}

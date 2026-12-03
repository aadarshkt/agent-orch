// Package fsutil holds the file operations that must stay safe in a
// directory an untrusted process has written to: resolving paths with
// symlinks followed, and copying trees without following links out of them.
package fsutil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Realpath returns p with every symlink resolved, like Python's
// os.path.realpath: components are resolved in order, so "link/.." means the
// link target's parent, and the part of the path that doesn't exist yet is
// kept as written. A dangling link is still followed, so a link aimed outside
// a directory can't slip through because its target doesn't exist.
func Realpath(p string) (string, error) {
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + "/" + p
	}
	resolved := "/"
	pending := strings.Split(p, "/")
	links := 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, name)
		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				resolved = next // doesn't exist (yet): take it as written
				continue
			}
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if links++; links > 255 {
			return "", fmt.Errorf("%s: too many levels of symbolic links", p)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	return resolved, nil
}

// IsInside reports whether path is root itself or below it. Both must
// already be resolved (see Realpath).
func IsInside(root, path string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// ErrEscapes is wrapped by ResolveInside's errors.
var ErrEscapes = errors.New("path escapes its root")

// ResolveInside joins relative onto root and resolves it, refusing any
// result outside root. Symlinks are resolved first, so a link pointing out
// is caught even when the path itself looks harmless.
func ResolveInside(root, relative string) (string, error) {
	if filepath.IsAbs(relative) {
		return "", fmt.Errorf("%w: must be relative: %q", ErrEscapes, relative)
	}
	realRoot, err := Realpath(root)
	if err != nil {
		return "", err
	}
	target, err := Realpath(realRoot + "/" + relative)
	if err != nil {
		return "", err
	}
	if !IsInside(realRoot, target) {
		return "", fmt.Errorf("%w: %q", ErrEscapes, relative)
	}
	return target, nil
}

// RemoveIfFileOrLink deletes path when it is a regular file or a symlink,
// so a following write replaces it instead of writing through a link.
func RemoveIfFileOrLink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode().IsRegular() || info.Mode()&fs.ModeSymlink != 0 {
		return os.Remove(path)
	}
	return nil
}

// CopyFile copies src's content, mode and modification time to dst
// (like shutil.copy2). An existing dst file or link is replaced, never
// written through.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := RemoveIfFileOrLink(dst); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}

// CopyTree copies the directory src into dst, merging with anything already
// there. Symlinks are copied as links, never followed, so a link in src
// can't pull in files from outside it. Sockets, devices and pipes are
// skipped.
func CopyTree(src, dst string) error {
	type dirMode struct {
		path string
		mode fs.FileMode
	}
	var dirs []dirMode
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch mode := info.Mode(); {
		case mode.IsDir():
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, dirMode{target, mode.Perm()})
		case mode&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := RemoveIfFileOrLink(target); err != nil {
				return err
			}
			return os.Symlink(link, target)
		case mode.IsRegular():
			return CopyFile(path, target)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Directory modes last, so a read-only directory is still filled first.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i].path, dirs[i].mode); err != nil {
			return err
		}
	}
	return nil
}

package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/flowgent-labs/mcpfather/pkg/generator/mcpvirtual/pipeline"
)

type commandOutputWriter struct {
	writer    io.Writer
	remaining int64
	size      int64
	newlines  int64
	last      byte
	truncated bool
	err       error
}

func (w *commandOutputWriter) Write(p []byte) (int, error) {
	keep := p[:min(int64(len(p)), w.remaining)]
	w.truncated = w.truncated || len(keep) < len(p)
	if len(keep) == 0 {
		return len(p), nil
	}
	n, err := w.writer.Write(keep)
	if err == nil && n != len(keep) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
		return n, err
	}
	w.remaining -= int64(n)
	w.size += int64(n)
	w.newlines += int64(bytes.Count(keep, []byte{'\n'}))
	w.last = keep[n-1]
	return len(p), nil
}

func (w *commandOutputWriter) lineCount() int64 {
	if w.size > 0 && w.last != '\n' {
		return w.newlines + 1
	}
	return w.newlines
}

type commandFile struct {
	root *os.Root
	file *os.File
	name string
	path string
	keep bool
}

func openCommandFile(workdir, path string) (*commandFile, error) {
	name, err := filepath.Localize(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workdir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return nil, err
	}
	if err = root.MkdirAll(filepath.Dir(name), 0700); err == nil {
		// Exclusive creation protects existing artifacts and concurrent calls.
		var file *os.File
		file, err = root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			return &commandFile{root: root, file: file, name: name, path: filepath.Join(workdir, name)}, nil
		}
	}
	root.Close()
	return nil, err
}

func (d *commandFile) cleanup() {
	d.file.Close()
	if !d.keep {
		d.root.Remove(d.name)
	}
	d.root.Close()
}

func moveCommandArtifact(ctx context.Context, source string, output pipeline.CommandOutput, path string) (string, error) {
	if source == "" {
		return "", errors.New("relay artifact.vm_path is required")
	}
	info, err := os.Lstat(source)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > output.MaxBytes {
		return "", errors.New("relay artifact must be a regular file within max_bytes")
	}
	src, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer src.Close()

	dest, err := openCommandFile(output.Workdir, path)
	if err != nil {
		return "", err
	}
	defer dest.cleanup()
	// Copy then remove also supports artifacts on a different filesystem.
	reader := &commandCopyReader{ctx: ctx, reader: src}
	n, err := io.Copy(dest.file, io.LimitReader(reader, info.Size()))
	if err != nil {
		return "", err
	}
	var extra [1]byte
	count, err := reader.Read(extra[:])
	if err != nil && err != io.EOF {
		return "", err
	}
	if n != info.Size() || count != 0 {
		return "", errors.New("relay artifact changed during move")
	}
	if err := dest.file.Close(); err != nil {
		return "", err
	}
	if err := src.Close(); err != nil {
		return "", err
	}
	if err := os.Remove(source); err != nil {
		return "", err
	}
	dest.keep = true
	return dest.path, nil
}

type commandCopyReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *commandCopyReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func readCommandArtifact(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := file.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, errors.New("local artifact changed after move")
	}
	return data, nil
}

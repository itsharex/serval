package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"serval/core/sshconn"
)

type agentDirEntry struct {
	Name  string
	Size  int64
	IsDir bool
}

type agentFS interface {
	ResolvePath(p, liveDir string) string
	List(path string) ([]agentDirEntry, error)
	Stat(path string) (size int64, mod time.Time, mode fs.FileMode, err error)
	ReadHead(ctx context.Context, path string, limit int64) (data []byte, totalSize int64, truncated bool, err error)
	ReadTail(ctx context.Context, path string, limit int64) (data []byte, totalSize int64, truncated bool, err error)
	WriteAtomic(ctx context.Context, path string, data []byte, expectExists bool, expectSize, expectUnix int64, mode fs.FileMode) error
	Label() string
}

type localAgentFS struct{}

func (localAgentFS) Label() string { return "本地" }

func (localAgentFS) ResolvePath(p, liveDir string) string {
	return resolveLocalAgentPath(p, liveDir)
}

func (localAgentFS) List(path string) ([]agentDirEntry, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	out := make([]agentDirEntry, 0, len(entries))
	for _, e := range entries {
		var size int64
		if info, iErr := e.Info(); iErr == nil {
			size = info.Size()
		}
		out = append(out, agentDirEntry{
			Name:  e.Name(),
			Size:  size,
			IsDir: e.IsDir(),
		})
	}
	return out, nil
}

func (localAgentFS) Stat(path string) (int64, time.Time, fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, time.Time{}, 0, err
	}
	return info.Size(), info.ModTime(), info.Mode(), nil
}

func (localAgentFS) ReadHead(_ context.Context, path string, limit int64) ([]byte, int64, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()
	return readLocalFileHead(f, limit)
}

func (localAgentFS) ReadTail(_ context.Context, path string, limit int64) ([]byte, int64, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer f.Close()
	return readLocalFileTail(f, limit)
}

func (localAgentFS) WriteAtomic(_ context.Context, path string, data []byte, expectExists bool, expectSize, expectUnix int64, mode fs.FileMode) error {
	return writeLocalFileAtomic(path, data, expectExists, expectSize, expectUnix, mode)
}

type sftpAgentFS struct {
	files *sshconn.Files
}

func (sftpAgentFS) Label() string { return "远端" }

func (s sftpAgentFS) ResolvePath(p, liveDir string) string {
	return resolveRemoteAgentPath(p, liveDir, s.files)
}

func (s sftpAgentFS) List(path string) ([]agentDirEntry, error) {
	entries, err := s.files.List(path)
	if err != nil {
		return nil, err
	}
	out := make([]agentDirEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, agentDirEntry{
			Name:  e.Name,
			Size:  e.Size,
			IsDir: e.IsDir,
		})
	}
	return out, nil
}

func (s sftpAgentFS) Stat(path string) (int64, time.Time, fs.FileMode, error) {
	return s.files.Stat(path)
}

func (s sftpAgentFS) ReadHead(ctx context.Context, path string, limit int64) ([]byte, int64, bool, error) {
	var totalSize int64
	if size, _, _, statErr := s.files.Stat(path); statErr == nil {
		totalSize = size
	}
	data, _, err := s.files.ReadLimited(ctx, path, limit)
	if err != nil {
		return nil, totalSize, false, err
	}
	return data, totalSize, false, nil
}

func (s sftpAgentFS) ReadTail(ctx context.Context, path string, limit int64) ([]byte, int64, bool, error) {
	var totalSize int64
	if size, _, _, statErr := s.files.Stat(path); statErr == nil {
		totalSize = size
	}
	data, _, truncated, err := s.files.ReadTailLimited(ctx, path, limit)
	return data, totalSize, truncated, err
}

func (s sftpAgentFS) WriteAtomic(ctx context.Context, path string, data []byte, expectExists bool, expectSize, expectUnix int64, mode fs.FileMode) error {
	return s.files.WriteOrCreateFile(ctx, path, data, expectExists, expectSize, expectUnix, mode, false)
}

func openAgentFS(snap aiSessionSnapshot, turnState *aiTurnExecState) (agentFS, error) {
	if snap.isLocal {
		return localAgentFS{}, nil
	}
	files, err := turnState.filesFor(snap.client)
	if err != nil {
		return nil, fmt.Errorf("打开 SFTP 通道失败：%w", err)
	}
	return sftpAgentFS{files: files}, nil
}

func readLocalFileHead(f *os.File, limit int64) (data []byte, totalSize int64, truncated bool, err error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	totalSize = info.Size()
	if totalSize == 0 {
		return nil, 0, false, nil
	}
	toRead := totalSize
	if toRead > limit {
		toRead = limit
		truncated = true
	}
	buf := make([]byte, toRead)
	n, rErr := io.ReadFull(f, buf)
	if rErr != nil && rErr != io.EOF && rErr != io.ErrUnexpectedEOF {
		return nil, totalSize, false, rErr
	}
	return buf[:n], totalSize, truncated, nil
}

func readLocalFileTail(f *os.File, limit int64) (data []byte, totalSize int64, truncated bool, err error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	totalSize = info.Size()
	if totalSize <= 0 {
		return nil, 0, false, nil
	}
	if totalSize > limit {
		truncated = true
		if _, err := f.Seek(-limit, io.SeekEnd); err != nil {
			return nil, totalSize, false, err
		}
	}
	buf := make([]byte, min(totalSize, limit))
	n, rErr := io.ReadFull(f, buf)
	if rErr != nil && rErr != io.EOF && rErr != io.ErrUnexpectedEOF {
		return nil, totalSize, false, rErr
	}
	data = buf[:n]
	if truncated {
		if idx := bytes.IndexByte(data, '\n'); idx >= 0 && idx+1 < len(data) {
			data = data[idx+1:]
		}
	}
	return data, totalSize, truncated, nil
}

func writeLocalFileAtomic(targetPath string, data []byte, expectExists bool, expectSize, expectUnix int64, mode fs.FileMode) error {
	info, err := os.Lstat(targetPath)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() {
			return errors.New("目标路径不是普通文件")
		}
		if !expectExists || info.Size() != expectSize || info.ModTime().Unix() != expectUnix {
			return sshconn.ErrRemoteChanged
		}
		if mode == 0 {
			mode = info.Mode().Perm()
		}
	case errors.Is(err, os.ErrNotExist):
		if expectExists {
			return sshconn.ErrRemoteChanged
		}
		if mode == 0 {
			mode = 0644
		}
	default:
		return err
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".serval-aiwrite-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if mode != 0 {
		_ = os.Chmod(tmpName, mode.Perm())
	}
	if err = os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

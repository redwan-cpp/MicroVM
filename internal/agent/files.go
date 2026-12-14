package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
)

// resolveBeneath makes openat2 refuse any path that would leave the
// scratch folder or pass through a symbolic link: the code a run starts
// can make links and FIFOs in /work, and the agent never follows them.
const resolveBeneath = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

// PutFiles writes the run's input files under the scratch folder. See
// agent.proto: once, after MountScratch, before the first Exec; every file
// created new, never through a link.
func (s *Server) PutFiles(ctx context.Context, req *agentv1.PutFilesRequest) (*agentv1.PutFilesResponse, error) {
	if err := CheckInputFiles(req.GetFiles()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.mu.Lock()
	switch {
	case s.scratchSize == 0:
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "PutFiles before MountScratch: /work is not mounted")
	case s.execStarted:
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "PutFiles after Exec: input files must be written before the command starts")
	case s.filesPut:
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "PutFiles was already called: it is accepted once")
	}
	s.filesPut = true
	s.mu.Unlock()

	root, err := unix.Open(s.scratch.Dir(), unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "open %s: %v", s.scratch.Dir(), err)
	}
	defer unix.Close(root) //nolint:errcheck // a directory opened read-only

	for _, f := range req.GetFiles() {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		if err := writeFile(root, f); err != nil {
			code := codes.Internal
			if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
				code = codes.ResourceExhausted
			}
			return nil, status.Errorf(code, "input file %q: %v", f.GetPath(), err)
		}
	}
	return &agentv1.PutFilesResponse{}, nil
}

// writeFile creates f under root: its folders as needed (DirMode), then
// the file itself, exclusively, with FileMode or ExecutableMode.
func writeFile(root int, f *agentv1.InputFile) error {
	parts := strings.Split(f.GetPath(), "/")
	dir := root
	for _, part := range parts[:len(parts)-1] {
		if err := unix.Mkdirat(dir, part, DirMode); err != nil && !errors.Is(err, unix.EEXIST) {
			closeIfNot(dir, root)
			return fmt.Errorf("make folder %q: %w", part, err)
		}
		next, err := unix.Openat2(dir, part, &unix.OpenHow{
			Flags:   unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
			Resolve: resolveBeneath,
		})
		closeIfNot(dir, root)
		if err != nil {
			return fmt.Errorf("open folder %q: %w", part, err)
		}
		dir = next
	}
	defer closeIfNot(dir, root)

	mode := uint32(FileMode)
	if f.GetExecutable() {
		mode = ExecutableMode
	}
	fd, err := unix.Openat2(dir, parts[len(parts)-1], &unix.OpenHow{
		Flags:   unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Mode:    uint64(mode),
		Resolve: resolveBeneath,
	})
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	file := os.NewFile(uintptr(fd), f.GetPath())
	// The umask may have taken bits away: set the mode exactly.
	if err := file.Chmod(os.FileMode(mode)); err != nil {
		_ = file.Close()
		return fmt.Errorf("chmod: %w", err)
	}
	if _, err := file.Write(f.GetContent()); err != nil {
		_ = file.Close()
		return fmt.Errorf("write: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

func closeIfNot(fd, keep int) {
	if fd != keep {
		_ = unix.Close(fd)
	}
}

// GetFiles reads the requested files back, in order: for each path one
// header, then (for a regular file) its bytes in chunks of at most
// MaxChunk, never more than the caps allow.
func (s *Server) GetFiles(req *agentv1.GetFilesRequest, stream agentv1.AgentService_GetFilesServer) error {
	perFile, total, err := CheckGetFiles(req)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	s.mu.Lock()
	mounted := s.scratchSize != 0
	s.mu.Unlock()
	if !mounted {
		return status.Error(codes.FailedPrecondition, "GetFiles before MountScratch: /work is not mounted")
	}
	root, err := unix.Open(s.scratch.Dir(), unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return status.Errorf(codes.FailedPrecondition, "open %s: %v", s.scratch.Dir(), err)
	}
	defer unix.Close(root) //nolint:errcheck // a directory opened read-only

	left := total
	for _, p := range req.GetPaths() {
		if err := stream.Context().Err(); err != nil {
			return status.FromContextError(err).Err()
		}
		sent, err := sendFile(stream, root, p, min(perFile, left))
		if err != nil {
			return err
		}
		left -= sent
	}
	return nil
}

// sendFile sends one path's header and at most limit bytes of it, and
// returns how many bytes it sent. Only an error of the stream itself is
// returned; a file that cannot be read is a header with its status.
func sendFile(stream agentv1.AgentService_GetFilesServer, root int, p string, limit uint64) (uint64, error) {
	header := func(st agentv1.FileStatus, size uint64, msg string) error {
		return stream.Send(&agentv1.GetFilesResponse{Event: &agentv1.GetFilesResponse_Header{
			Header: &agentv1.FileHeader{Path: p, Status: st, Size: size, Error: msg},
		}})
	}
	// O_NONBLOCK: opening a FIFO for reading must not wait for a writer.
	// RESOLVE_NO_XDEV: only files on the scratch disk itself; something
	// mounted inside /work (the guest is root) is not read.
	fd, err := unix.Openat2(root, p, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NOCTTY,
		Resolve: resolveBeneath | unix.RESOLVE_NO_XDEV,
	})
	switch {
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENOTDIR):
		return 0, header(agentv1.FileStatus_FILE_STATUS_MISSING, 0, "")
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.EXDEV):
		// A symbolic link, at the end of the path or on the way, or a
		// path that crosses into another file system.
		return 0, header(agentv1.FileStatus_FILE_STATUS_NOT_REGULAR, 0, "")
	case err != nil:
		return 0, header(agentv1.FileStatus_FILE_STATUS_ERROR, 0, "open: "+err.Error())
	}
	file := os.NewFile(uintptr(fd), p)
	defer file.Close() //nolint:errcheck // opened read-only

	info, err := file.Stat()
	if err != nil {
		return 0, header(agentv1.FileStatus_FILE_STATUS_ERROR, 0, "stat: "+err.Error())
	}
	if !info.Mode().IsRegular() {
		return 0, header(agentv1.FileStatus_FILE_STATUS_NOT_REGULAR, 0, "")
	}
	size := uint64(max(info.Size(), 0))
	// A regular file never blocks; clear O_NONBLOCK anyway, so a read is
	// an ordinary read.
	_ = unix.SetNonblock(fd, false)
	if err := header(agentv1.FileStatus_FILE_STATUS_OK, size, ""); err != nil {
		return 0, err
	}
	want := min(size, limit)
	buf := make([]byte, MaxChunk)
	var sent uint64
	r := io.LimitReader(file, int64(want)) //nolint:gosec // G115: at most 4 MiB
	for sent < want {
		n, err := r.Read(buf)
		if n > 0 {
			// A copy per message: gRPC says a sent message must not change
			// afterwards (a stats handler may read it later).
			chunk := bytes.Clone(buf[:n])
			if err := stream.Send(&agentv1.GetFilesResponse{Event: &agentv1.GetFilesResponse_Data{Data: chunk}}); err != nil {
				return sent, err
			}
			sent += uint64(n)
		}
		if err != nil {
			// The file shrank, or a read failed: the host sees fewer bytes
			// than the header's size, and reports the file as cut short.
			break
		}
	}
	return sent, nil
}

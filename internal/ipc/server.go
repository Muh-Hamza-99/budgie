package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Handler handles a single NDJSON RPC request. For streaming methods, call sendStream(event)
// repeatedly and return (nil, nil) when done.
type Handler func(ctx context.Context, req Request, sendStream func(any) error) (any, error)

// Server serves NDJSON RPCs and event streams over a 0600 Unix domain socket.
type Server struct {
	socketPath string
	handler    Handler

	mu       sync.Mutex
	listener net.Listener
	wg       sync.WaitGroup
}

func NewServer(socketPath string, handler Handler) *Server {
	return &Server{
		socketPath: socketPath,
		handler:    handler,
	}
}

// Listen binds the Unix domain socket (cleaning up any stale socket safely) with 0600 perms.
func (s *Server) Listen() error {
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
		return fmt.Errorf("ipc mkdir: %w", err)
	}
	if _, err := os.Stat(s.socketPath); err == nil {
		// Probe existing socket: if active, another daemon is running; otherwise stale.
		conn, dialErr := net.DialTimeout("unix", s.socketPath, 150*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			return fmt.Errorf("daemon already listening on %s", s.socketPath)
		}
		if rmErr := os.Remove(s.socketPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("remove stale socket: %w", rmErr)
		}
	}

	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", s.socketPath, err)
	}
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(s.socketPath)
		return fmt.Errorf("chmod socket 0600: %w", err)
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()
	return nil
}

// Serve accepts incoming Unix socket connections until ctx is canceled or Close is called.
func (s *Server) Serve(ctx context.Context) error {
	s.mu.Lock()
	ln := s.listener
	s.mu.Unlock()
	if ln == nil {
		if err := s.Listen(); err != nil {
			return err
		}
		s.mu.Lock()
		ln = s.listener
		s.mu.Unlock()
	}

	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				s.wg.Wait()
				return nil
			}
			continue
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			s.serveConn(ctx, c)
		}(conn)
	}
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var writeMu sync.Mutex
	bw := bufio.NewWriterSize(conn, 16*1024)
	writeResp := func(r Response) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if _, err := bw.Write(b); err != nil {
			return err
		}
		return bw.Flush()
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = writeResp(Response{Error: "invalid json request: " + err.Error(), Done: true})
			continue
		}

		streamed := false
		sendStream := func(item any) error {
			streamed = true
			raw, err := json.Marshal(item)
			if err != nil {
				return err
			}
			return writeResp(Response{ID: req.ID, Result: raw, Stream: true})
		}

		reqCtx := connCtx
		var reqCancel context.CancelFunc
		if req.Method == MethodAuthLogin || req.Method == MethodEventsSubscribe {
			// Streaming RPCs never receive further client frames; watch for EOF so
			// Ctrl+C on the client cancels the server handler immediately.
			reqCtx, reqCancel = context.WithCancel(connCtx)
			go func() {
				var b [1]byte
				_, _ = conn.Read(b[:])
				reqCancel()
			}()
		}

		res, err := s.handler(reqCtx, req, sendStream)
		if reqCancel != nil {
			reqCancel()
		}
		if err != nil {
			_ = writeResp(Response{ID: req.ID, Error: err.Error(), Done: true})
			continue
		}
		if streamed {
			_ = writeResp(Response{ID: req.ID, Done: true})
			continue
		}
		var raw json.RawMessage
		if res != nil {
			raw, err = json.Marshal(res)
			if err != nil {
				_ = writeResp(Response{ID: req.ID, Error: err.Error(), Done: true})
				continue
			}
		}
		if err := writeResp(Response{ID: req.ID, Result: raw, Done: true}); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return
			}
		}
	}
}

// Close closes the Unix socket listener and removes the socket file.
func (s *Server) Close() error {
	s.mu.Lock()
	ln := s.listener
	s.listener = nil
	s.mu.Unlock()
	var err error
	if ln != nil {
		err = ln.Close()
		_ = os.Remove(s.socketPath)
	}
	return err
}

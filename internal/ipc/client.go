package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// Client speaks NDJSON over a Unix domain socket to the Budgie daemon.
type Client struct {
	socketPath string
	seq        atomic.Uint64
}

func NewClient(socketPath string) *Client {
	return &Client{socketPath: socketPath}
}

// Ping checks whether a daemon is actively accepting connections on the socket.
func (c *Client) Ping(ctx context.Context) bool {
	var d net.Dialer
	d.Timeout = 200 * time.Millisecond
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Call executes a single request/response RPC over the Unix domain socket.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	if err := c.writeReq(conn, method, params); err != nil {
		return err
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return err
		}
		return errors.New("ipc: unexpected EOF from daemon")
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return fmt.Errorf("ipc decode response: %w", err)
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("ipc decode result: %w", err)
		}
	}
	return nil
}

// Stream invokes a streaming RPC (such as events.subscribe or auth.login) and invokes onEvent
// for each streamed Event until the stream completes or ctx is canceled.
func (c *Client) Stream(ctx context.Context, method string, params any, onEvent func(Event) error) error {
	conn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	if err := c.writeReq(conn, method, params); err != nil {
		return err
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var resp Response
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
			return err
		}
		if resp.Error != "" {
			return errors.New(resp.Error)
		}
		if resp.Stream && len(resp.Result) > 0 {
			var evt Event
			if err := json.Unmarshal(resp.Result, &evt); err != nil {
				return err
			}
			if err := onEvent(evt); err != nil {
				return err
			}
		}
		if resp.Done {
			return nil
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return sc.Err()
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	d.Timeout = 2 * time.Second
	return d.DialContext(ctx, "unix", c.socketPath)
}

func (c *Client) writeReq(conn net.Conn, method string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	req := Request{
		ID:     fmt.Sprintf("%d", c.seq.Add(1)),
		Method: method,
		Params: rawParams,
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = conn.Write(b)
	return err
}

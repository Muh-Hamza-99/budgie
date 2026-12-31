package transport

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// RawConn abstracts a binary message-oriented transport (WebSocket in prod, pipe in tests).
type RawConn interface {
	ReadMessage(ctx context.Context) ([]byte, error)
	WriteMessage(ctx context.Context, data []byte) error
	Close() error
}

// WSConn adapts *websocket.Conn to RawConn.
type WSConn struct {
	conn *websocket.Conn
}

// DialWebSocket opens a binary WebSocket connection to WhatsApp Web servers.
func DialWebSocket(ctx context.Context, wsURL string, httpClient *http.Client) (*WSConn, error) {
	if wsURL == "" {
		wsURL = WhatsAppWSURL
	}
	headers := http.Header{
		"Origin":        {WhatsAppOrigin},
		"Cache-Control": {"no-cache"},
		"Pragma":        {"no-cache"},
	}
	opts := &websocket.DialOptions{
		HTTPHeader: headers,
		HTTPClient: httpClient,
	}
	conn, _, err := websocket.Dial(ctx, wsURL, opts)
	if err != nil {
		return nil, fmt.Errorf("dial websocket %s: %w", wsURL, err)
	}
	conn.SetReadLimit(FrameMaxSize)
	return &WSConn{conn: conn}, nil
}

func (w *WSConn) ReadMessage(ctx context.Context) ([]byte, error) {
	for {
		typ, data, err := w.conn.Read(ctx)
		if err != nil {
			return nil, err
		}
		if typ == websocket.MessageBinary {
			return data, nil
		}
	}
}

func (w *WSConn) WriteMessage(ctx context.Context, data []byte) error {
	return w.conn.Write(ctx, websocket.MessageBinary, data)
}

func (w *WSConn) Close() error {
	return w.conn.Close(websocket.StatusNormalClosure, "")
}

// FrameConn wraps a RawConn with WhatsApp's 3-byte big-endian length-prefixed framing
// and one-shot initial protocol header (WA\x06\x03 or edge-routing header).
type FrameConn struct {
	raw RawConn

	wmu    sync.Mutex
	header []byte // sent once on the very first outgoing frame

	rmu     sync.Mutex
	pending []byte
}

func NewFrameConn(raw RawConn, header []byte) *FrameConn {
	hdr := make([]byte, len(header))
	copy(hdr, header)
	return &FrameConn{
		raw:    raw,
		header: hdr,
	}
}

// SendFrame writes a single 3-byte-length-prefixed frame.
func (f *FrameConn) SendFrame(ctx context.Context, payload []byte) error {
	if len(payload) >= FrameMaxSize {
		return ErrFrameTooLarge
	}
	f.wmu.Lock()
	defer f.wmu.Unlock()

	hdrLen := len(f.header)
	buf := make([]byte, hdrLen+FrameLengthSize+len(payload))
	if hdrLen > 0 {
		copy(buf[:hdrLen], f.header)
		f.header = nil
	}
	n := len(payload)
	buf[hdrLen] = byte(n >> 16)
	buf[hdrLen+1] = byte(n >> 8)
	buf[hdrLen+2] = byte(n)
	copy(buf[hdrLen+FrameLengthSize:], payload)

	return f.raw.WriteMessage(ctx, buf)
}

// ReadFrame reads the next complete 3-byte-length-prefixed frame, reassembling across WebSocket chunks.
func (f *FrameConn) ReadFrame(ctx context.Context) ([]byte, error) {
	f.rmu.Lock()
	defer f.rmu.Unlock()

	for {
		if len(f.pending) >= FrameLengthSize {
			frameLen := (int(f.pending[0]) << 16) | (int(f.pending[1]) << 8) | int(f.pending[2])
			if len(f.pending) >= FrameLengthSize+frameLen {
				frame := make([]byte, frameLen)
				copy(frame, f.pending[FrameLengthSize:FrameLengthSize+frameLen])
				f.pending = f.pending[FrameLengthSize+frameLen:]
				if len(f.pending) == 0 {
					f.pending = nil
				}
				return frame, nil
			}
		}
		chunk, err := f.raw.ReadMessage(ctx)
		if err != nil {
			return nil, err
		}
		f.pending = append(f.pending, chunk...)
	}
}

func (f *FrameConn) Close() error {
	return f.raw.Close()
}

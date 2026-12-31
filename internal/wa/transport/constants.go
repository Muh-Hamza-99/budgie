package transport

import (
	"errors"
	"time"

	waBinary "budgie/internal/wa/binary"
)

const (
	WhatsAppWSURL        = "wss://web.whatsapp.com/ws/chat"
	WhatsAppOrigin       = "https://web.whatsapp.com"
	NoiseStartPattern    = "Noise_XX_25519_AESGCM_SHA256\x00\x00\x00\x00"
	WAMagicValue         = 6
	FrameLengthSize      = 3
	FrameMaxSize         = 1 << 24
	HandshakeTimeout     = 20 * time.Second
	WACertIssuerSerial   = 0
)

// WAConnHeader is the 4-byte protocol header prepended to the first WebSocket frame.
var WAConnHeader = []byte{'W', 'A', WAMagicValue, waBinary.DictVersion}

// WACertPubKey is WhatsApp's pinned root XEd25519 public key for server Noise certificates.
var WACertPubKey = [32]byte{
	0x14, 0x23, 0x75, 0x57, 0x4d, 0x0a, 0x58, 0x71,
	0x66, 0xaa, 0xe7, 0x1e, 0xbe, 0x51, 0x64, 0x37,
	0xc4, 0xa2, 0x8b, 0x73, 0xe3, 0x69, 0x5c, 0x6c,
	0xe1, 0xf7, 0xf9, 0x54, 0x5d, 0xa8, 0xee, 0x6b,
}

var (
	ErrFrameTooLarge    = errors.New("transport: frame exceeds 16 MiB limit")
	ErrConnClosed       = errors.New("transport: connection closed")
	ErrHandshakeTimeout = errors.New("transport: noise handshake timed out")
	ErrInvalidCert      = errors.New("transport: invalid server noise certificate")
)

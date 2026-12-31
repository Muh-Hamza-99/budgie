package types

import (
	"fmt"
	"strconv"
	"strings"
)

// Known WhatsApp JID servers.
const (
	DefaultUserServer = "s.whatsapp.net"
	GroupServer       = "g.us"
	LegacyUserServer  = "c.us"
	BroadcastServer   = "broadcast"
	HiddenUserServer  = "lid"
	MessengerServer   = "msgr"
	InteropServer     = "interop"
	NewsletterServer  = "newsletter"
	HostedServer      = "hosted"
	HostedLIDServer   = "hosted.lid"
	BotServer         = "bot"
)

// Domain types encoded in AD-JID binary tokens.
const (
	WhatsAppDomain  uint8 = 0
	LIDDomain       uint8 = 1
	HostedDomain    uint8 = 128
	HostedLIDDomain uint8 = 129
)

var (
	EmptyJID           = JID{}
	ServerJID          = NewJID("", DefaultUserServer)
	GroupServerJID     = NewJID("", GroupServer)
	BroadcastServerJID = NewJID("", BroadcastServer)
	StatusBroadcastJID = NewJID("status", BroadcastServer)
)

// JID represents a WhatsApp user, device, group, or server identifier.
type JID struct {
	User       string
	RawAgent   uint8
	Device     uint16
	Integrator uint16
	Server     string
}

// NewJID creates a standard user/group/server JID.
func NewJID(user, server string) JID {
	return JID{User: user, Server: server}
}

// NewADJID creates a device-addressed JID from wire domain/agent and device IDs.
func NewADJID(user string, agent, device uint8) JID {
	var server string
	switch agent {
	case LIDDomain:
		server = HiddenUserServer
		agent = 0
	case HostedDomain:
		server = HostedServer
		agent = 0
	case HostedLIDDomain:
		server = HostedLIDServer
		agent = 0
	default:
		server = DefaultUserServer
	}
	return JID{
		User:     user,
		RawAgent: agent,
		Device:   uint16(device),
		Server:   server,
	}
}

// ActualAgent returns the wire domain type corresponding to the JID server.
func (j JID) ActualAgent() uint8 {
	switch j.Server {
	case DefaultUserServer:
		return WhatsAppDomain
	case HiddenUserServer:
		return LIDDomain
	case HostedServer:
		return HostedDomain
	case HostedLIDServer:
		return HostedLIDDomain
	default:
		return j.RawAgent
	}
}

// ToNonAD returns a copy of the JID stripped of agent and device components.
func (j JID) ToNonAD() JID {
	return JID{
		User:       j.User,
		Server:     j.Server,
		Integrator: j.Integrator,
	}
}

// SignalAddressUser returns the Signal protocol user identifier (including non-zero domain suffix).
func (j JID) SignalAddressUser() string {
	agent := j.ActualAgent()
	if agent != 0 {
		return j.User + "_" + strconv.Itoa(int(agent))
	}
	return j.User
}

// SignalAddress returns the canonical "<user>.<device>" Signal store key.
func (j JID) SignalAddress() string {
	return j.SignalAddressUser() + "." + strconv.Itoa(int(j.Device))
}

// UserInt parses the numeric user component (for phone-number / LID JIDs).
func (j JID) UserInt() uint64 {
	n, _ := strconv.ParseUint(j.User, 10, 64)
	return n
}

func (j JID) IsEmpty() bool { return j.Server == "" }
func (j JID) IsGroup() bool { return j.Server == GroupServer }
func (j JID) IsLID() bool   { return j.Server == HiddenUserServer }

// ADString returns the full agent+device representation ("user.agent:device@server").
func (j JID) ADString() string {
	return fmt.Sprintf("%s.%d:%d@%s", j.User, j.RawAgent, j.Device, j.Server)
}

// String renders the canonical JID string that ParseJID can round-trip.
func (j JID) String() string {
	if j.Server == "" {
		return ""
	}
	if j.RawAgent > 0 {
		return fmt.Sprintf("%s.%d:%d@%s", j.User, j.RawAgent, j.Device, j.Server)
	}
	if j.Device > 0 {
		return fmt.Sprintf("%s:%d@%s", j.User, j.Device, j.Server)
	}
	if j.User != "" {
		return j.User + "@" + j.Server
	}
	return j.Server
}

func (j JID) MarshalText() ([]byte, error) {
	return []byte(j.String()), nil
}

func (j *JID) UnmarshalText(val []byte) error {
	parsed, err := ParseJID(string(val))
	if err != nil {
		return err
	}
	*j = parsed
	return nil
}

// ParseJID parses standard ("user@server"), device ("user:dev@server"),
// AD ("user.agent:dev@server"), and server-only ("s.whatsapp.net") JIDs.
func ParseJID(raw string) (JID, error) {
	if raw == "" {
		return EmptyJID, nil
	}
	at := strings.IndexByte(raw, '@')
	if at < 0 {
		return NewJID("", raw), nil
	}
	userPart := raw[:at]
	server := raw[at+1:]
	j := JID{User: userPart, Server: server}

	if dot := strings.IndexByte(userPart, '.'); dot >= 0 {
		if strings.IndexByte(userPart[dot+1:], '.') >= 0 {
			return j, fmt.Errorf("unexpected multiple dots in JID %q", raw)
		}
		j.User = userPart[:dot]
		ad := userPart[dot+1:]
		if colon := strings.IndexByte(ad, ':'); colon >= 0 {
			if strings.IndexByte(ad[colon+1:], ':') >= 0 {
				return j, fmt.Errorf("unexpected multiple colons in JID %q", raw)
			}
			agent, err := strconv.Atoi(ad[:colon])
			if err != nil {
				return j, fmt.Errorf("parse JID agent: %w", err)
			}
			dev, err := strconv.Atoi(ad[colon+1:])
			if err != nil {
				return j, fmt.Errorf("parse JID device: %w", err)
			}
			j.RawAgent = uint8(agent)
			j.Device = uint16(dev)
		} else {
			agent, err := strconv.Atoi(ad)
			if err != nil {
				return j, fmt.Errorf("parse JID agent: %w", err)
			}
			j.RawAgent = uint8(agent)
		}
	} else if colon := strings.IndexByte(userPart, ':'); colon >= 0 {
		if strings.IndexByte(userPart[colon+1:], ':') >= 0 {
			return j, fmt.Errorf("unexpected multiple colons in JID %q", raw)
		}
		j.User = userPart[:colon]
		dev, err := strconv.Atoi(userPart[colon+1:])
		if err != nil {
			return j, fmt.Errorf("parse JID device: %w", err)
		}
		j.Device = uint16(dev)
	}
	return j, nil
}

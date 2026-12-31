package wire

// --- Core E2E Message types (WAWebProtobufsE2E + WACommon) ---

type MessageKey struct {
	RemoteJID   string // field 1
	FromMe      bool   // field 2
	HasFromMe   bool
	ID          string // field 3
	Participant string // field 4
}

type ContextInfo struct {
	StanzaID      string   // field 1
	Participant   string   // field 2
	QuotedMessage *Message // field 3
	RemoteJID     string   // field 4
	MentionedJID  []string // field 15
}

type ExtendedTextMessage struct {
	Text        string       // field 1
	ContextInfo *ContextInfo // field 17
}

type MediaAttachment struct {
	URL           string
	Mimetype      string
	Caption       string
	FileName      string
	FileSHA256    []byte
	FileLength    uint64
	MediaKey      []byte
	FileEncSHA256 []byte
	DirectPath    string
	JPEGThumbnail []byte
	Seconds       uint32
	PTT           bool
	Width         uint32
	Height        uint32
	ContextInfo   *ContextInfo
}

type ReactionMessage struct {
	Key               MessageKey // field 1
	Text              string     // field 2 (empty string removes reaction)
	SenderTimestampMS int64      // field 4
}

type SenderKeyDistributionMessage struct {
	GroupID                             string // field 1
	AxolotlSenderKeyDistributionMessage []byte // field 2
}

type DeviceSentMessage struct {
	DestinationJID string   // field 1
	Message        *Message // field 2
	Phash          string   // field 3
}

type HistorySyncNotification struct {
	FileSHA256                      []byte // field 1
	FileLength                      uint64 // field 2
	MediaKey                        []byte // field 3
	FileEncSHA256                   []byte // field 4
	DirectPath                      string // field 5
	SyncType                        uint32 // field 6
	ChunkOrder                      uint32 // field 7
	Progress                        uint32 // field 9
	InitialHistBootstrapInlineBytes []byte // field 11
}

type AppStateSyncKey struct {
	KeyID     []byte // keyID.keyID (1 -> 1)
	KeyData   []byte // keyData.keyData (2 -> 1)
	Timestamp int64  // keyData.timestamp (2 -> 3)
}

const (
	ProtocolTypeRevoke                 uint32 = 0
	ProtocolTypeHistorySyncNotif       uint32 = 5
	ProtocolTypeAppStateSyncKeyShare   uint32 = 6
	ProtocolTypeAppStateSyncKeyRequest uint32 = 7
	ProtocolTypeMessageEdit            uint32 = 14
)

type ProtocolMessage struct {
	Key                     *MessageKey              // field 1
	Type                    uint32                   // field 2
	HistorySyncNotification *HistorySyncNotification // field 6
	AppStateSyncKeys        []AppStateSyncKey        // field 7 (AppStateSyncKeyShare.keys)
	EditedMessage           *Message                 // field 14
	TimestampMS             int64                    // field 15
}

type Message struct {
	Conversation                 string                        // field 1
	SenderKeyDistributionMessage *SenderKeyDistributionMessage // field 2
	ImageMessage                 *MediaAttachment              // field 3
	ExtendedTextMessage          *ExtendedTextMessage          // field 6
	DocumentMessage              *MediaAttachment              // field 7
	AudioMessage                 *MediaAttachment              // field 8
	VideoMessage                 *MediaAttachment              // field 9
	ProtocolMessage              *ProtocolMessage              // field 12
	DeviceSentMessage            *DeviceSentMessage            // field 31
	ViewOnceMessage              *Message                      // field 37 (FutureProofMessage.message = 1)
	EphemeralMessage             *Message                      // field 40 (FutureProofMessage.message = 1)
	ReactionMessage              *ReactionMessage              // field 46
	DocumentWithCaptionMessage   *Message                      // field 53
	EditedMessage                *Message                      // field 58
}

// Unwrap extracts the inner Message from ephemeral / viewOnce / deviceSent wrappers.
func (m *Message) Unwrap() *Message {
	cur := m
	for cur != nil {
		switch {
		case cur.DeviceSentMessage != nil && cur.DeviceSentMessage.Message != nil:
			cur = cur.DeviceSentMessage.Message
		case cur.EphemeralMessage != nil:
			cur = cur.EphemeralMessage
		case cur.ViewOnceMessage != nil:
			cur = cur.ViewOnceMessage
		case cur.DocumentWithCaptionMessage != nil:
			cur = cur.DocumentWithCaptionMessage
		case cur.EditedMessage != nil:
			cur = cur.EditedMessage
		default:
			return cur
		}
	}
	return nil
}

// ExtractText returns the primary human-readable text body or caption.
func (m *Message) ExtractText() string {
	u := m.Unwrap()
	if u == nil {
		return ""
	}
	switch {
	case u.Conversation != "":
		return u.Conversation
	case u.ExtendedTextMessage != nil:
		return u.ExtendedTextMessage.Text
	case u.ImageMessage != nil:
		return u.ImageMessage.Caption
	case u.VideoMessage != nil:
		return u.VideoMessage.Caption
	case u.DocumentMessage != nil:
		if u.DocumentMessage.Caption != "" {
			return u.DocumentMessage.Caption
		}
		return u.DocumentMessage.FileName
	default:
		return ""
	}
}

func (k MessageKey) Marshal() []byte {
	var b []byte
	if k.RemoteJID != "" {
		b = AppendString(b, 1, k.RemoteJID)
	}
	if k.HasFromMe || k.FromMe {
		b = AppendBool(b, 2, k.FromMe)
	}
	if k.ID != "" {
		b = AppendString(b, 3, k.ID)
	}
	if k.Participant != "" {
		b = AppendString(b, 4, k.Participant)
	}
	return b
}

func UnmarshalMessageKey(b []byte) (MessageKey, error) {
	var k MessageKey
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return k, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return k, err
			}
			k.RemoteJID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return k, err
			}
			k.FromMe = v != 0
			k.HasFromMe = true
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return k, err
			}
			k.ID = string(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return k, err
			}
			k.Participant = string(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return k, err
			}
			b = b[n:]
		}
	}
	return k, nil
}

func (c *ContextInfo) Marshal() []byte {
	var b []byte
	if c.StanzaID != "" {
		b = AppendString(b, 1, c.StanzaID)
	}
	if c.Participant != "" {
		b = AppendString(b, 2, c.Participant)
	}
	if c.QuotedMessage != nil {
		b = AppendBytes(b, 3, c.QuotedMessage.Marshal())
	}
	if c.RemoteJID != "" {
		b = AppendString(b, 4, c.RemoteJID)
	}
	for _, j := range c.MentionedJID {
		b = AppendString(b, 15, j)
	}
	return b
}

func UnmarshalContextInfo(b []byte) (ContextInfo, error) {
	var c ContextInfo
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return c, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.StanzaID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.Participant = string(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			b = b[n:]
			qm, err := UnmarshalMessage(raw)
			if err != nil {
				return c, err
			}
			c.QuotedMessage = &qm
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.RemoteJID = string(raw)
			b = b[n:]
		case num == 15 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.MentionedJID = append(c.MentionedJID, string(raw))
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return c, err
			}
			b = b[n:]
		}
	}
	return c, nil
}

func (m *Message) Marshal() []byte {
	var b []byte
	if m.Conversation != "" {
		b = AppendString(b, 1, m.Conversation)
	}
	if m.SenderKeyDistributionMessage != nil {
		var s []byte
		s = AppendString(s, 1, m.SenderKeyDistributionMessage.GroupID)
		s = AppendBytes(s, 2, m.SenderKeyDistributionMessage.AxolotlSenderKeyDistributionMessage)
		b = AppendBytes(b, 2, s)
	}
	if m.ImageMessage != nil {
		b = AppendBytes(b, 3, marshalImageMessage(m.ImageMessage))
	}
	if m.ExtendedTextMessage != nil {
		var e []byte
		e = AppendString(e, 1, m.ExtendedTextMessage.Text)
		if m.ExtendedTextMessage.ContextInfo != nil {
			e = AppendBytes(e, 17, m.ExtendedTextMessage.ContextInfo.Marshal())
		}
		b = AppendBytes(b, 6, e)
	}
	if m.DocumentMessage != nil {
		b = AppendBytes(b, 7, marshalDocumentMessage(m.DocumentMessage))
	}
	if m.AudioMessage != nil {
		b = AppendBytes(b, 8, marshalAudioMessage(m.AudioMessage))
	}
	if m.VideoMessage != nil {
		b = AppendBytes(b, 9, marshalVideoMessage(m.VideoMessage))
	}
	if m.ProtocolMessage != nil {
		b = AppendBytes(b, 12, m.ProtocolMessage.Marshal())
	}
	if m.DeviceSentMessage != nil {
		var d []byte
		d = AppendString(d, 1, m.DeviceSentMessage.DestinationJID)
		if m.DeviceSentMessage.Message != nil {
			d = AppendBytes(d, 2, m.DeviceSentMessage.Message.Marshal())
		}
		if m.DeviceSentMessage.Phash != "" {
			d = AppendString(d, 3, m.DeviceSentMessage.Phash)
		}
		b = AppendBytes(b, 31, d)
	}
	if m.ReactionMessage != nil {
		var r []byte
		r = AppendBytes(r, 1, m.ReactionMessage.Key.Marshal())
		r = AppendString(r, 2, m.ReactionMessage.Text)
		if m.ReactionMessage.SenderTimestampMS != 0 {
			r = AppendInt64(r, 4, m.ReactionMessage.SenderTimestampMS)
		}
		b = AppendBytes(b, 46, r)
	}
	return b
}

func (p *ProtocolMessage) Marshal() []byte {
	var b []byte
	if p.Key != nil {
		b = AppendBytes(b, 1, p.Key.Marshal())
	}
	b = AppendUint32(b, 2, p.Type)
	if p.EditedMessage != nil {
		b = AppendBytes(b, 14, p.EditedMessage.Marshal())
	}
	if p.TimestampMS != 0 {
		b = AppendInt64(b, 15, p.TimestampMS)
	}
	return b
}

func marshalImageMessage(a *MediaAttachment) []byte {
	var b []byte
	if a.URL != "" {
		b = AppendString(b, 1, a.URL)
	}
	if a.Mimetype != "" {
		b = AppendString(b, 2, a.Mimetype)
	}
	if a.Caption != "" {
		b = AppendString(b, 3, a.Caption)
	}
	if len(a.FileSHA256) > 0 {
		b = AppendBytes(b, 4, a.FileSHA256)
	}
	if a.FileLength > 0 {
		b = AppendUint64(b, 5, a.FileLength)
	}
	if a.Height > 0 {
		b = AppendUint32(b, 6, a.Height)
	}
	if a.Width > 0 {
		b = AppendUint32(b, 7, a.Width)
	}
	if len(a.MediaKey) > 0 {
		b = AppendBytes(b, 8, a.MediaKey)
	}
	if len(a.FileEncSHA256) > 0 {
		b = AppendBytes(b, 9, a.FileEncSHA256)
	}
	if a.DirectPath != "" {
		b = AppendString(b, 11, a.DirectPath)
	}
	if len(a.JPEGThumbnail) > 0 {
		b = AppendBytes(b, 16, a.JPEGThumbnail)
	}
	if a.ContextInfo != nil {
		b = AppendBytes(b, 17, a.ContextInfo.Marshal())
	}
	return b
}

func marshalDocumentMessage(a *MediaAttachment) []byte {
	var b []byte
	if a.URL != "" {
		b = AppendString(b, 1, a.URL)
	}
	if a.Mimetype != "" {
		b = AppendString(b, 2, a.Mimetype)
	}
	if a.FileName != "" {
		b = AppendString(b, 3, a.FileName)
	}
	if len(a.FileSHA256) > 0 {
		b = AppendBytes(b, 4, a.FileSHA256)
	}
	if a.FileLength > 0 {
		b = AppendUint64(b, 5, a.FileLength)
	}
	if len(a.MediaKey) > 0 {
		b = AppendBytes(b, 7, a.MediaKey)
	}
	if a.FileName != "" {
		b = AppendString(b, 8, a.FileName)
	}
	if len(a.FileEncSHA256) > 0 {
		b = AppendBytes(b, 9, a.FileEncSHA256)
	}
	if a.DirectPath != "" {
		b = AppendString(b, 10, a.DirectPath)
	}
	if a.ContextInfo != nil {
		b = AppendBytes(b, 17, a.ContextInfo.Marshal())
	}
	if a.Caption != "" {
		b = AppendString(b, 20, a.Caption)
	}
	return b
}

func marshalAudioMessage(a *MediaAttachment) []byte {
	var b []byte
	if a.URL != "" {
		b = AppendString(b, 1, a.URL)
	}
	if a.Mimetype != "" {
		b = AppendString(b, 2, a.Mimetype)
	}
	if len(a.FileSHA256) > 0 {
		b = AppendBytes(b, 3, a.FileSHA256)
	}
	if a.FileLength > 0 {
		b = AppendUint64(b, 4, a.FileLength)
	}
	if a.Seconds > 0 {
		b = AppendUint32(b, 5, a.Seconds)
	}
	if a.PTT {
		b = AppendBool(b, 6, true)
	}
	if len(a.MediaKey) > 0 {
		b = AppendBytes(b, 7, a.MediaKey)
	}
	if len(a.FileEncSHA256) > 0 {
		b = AppendBytes(b, 8, a.FileEncSHA256)
	}
	if a.DirectPath != "" {
		b = AppendString(b, 9, a.DirectPath)
	}
	if a.ContextInfo != nil {
		b = AppendBytes(b, 17, a.ContextInfo.Marshal())
	}
	return b
}

func marshalVideoMessage(a *MediaAttachment) []byte {
	var b []byte
	if a.URL != "" {
		b = AppendString(b, 1, a.URL)
	}
	if a.Mimetype != "" {
		b = AppendString(b, 2, a.Mimetype)
	}
	if len(a.FileSHA256) > 0 {
		b = AppendBytes(b, 3, a.FileSHA256)
	}
	if a.FileLength > 0 {
		b = AppendUint64(b, 4, a.FileLength)
	}
	if a.Seconds > 0 {
		b = AppendUint32(b, 5, a.Seconds)
	}
	if len(a.MediaKey) > 0 {
		b = AppendBytes(b, 6, a.MediaKey)
	}
	if a.Caption != "" {
		b = AppendString(b, 7, a.Caption)
	}
	if a.Height > 0 {
		b = AppendUint32(b, 9, a.Height)
	}
	if a.Width > 0 {
		b = AppendUint32(b, 10, a.Width)
	}
	if len(a.FileEncSHA256) > 0 {
		b = AppendBytes(b, 11, a.FileEncSHA256)
	}
	if a.DirectPath != "" {
		b = AppendString(b, 13, a.DirectPath)
	}
	if a.ContextInfo != nil {
		b = AppendBytes(b, 17, a.ContextInfo.Marshal())
	}
	return b
}

func UnmarshalMessage(b []byte) (Message, error) {
	var m Message
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.Conversation = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			sk, err := unmarshalSKDM(raw)
			if err != nil {
				return m, err
			}
			m.SenderKeyDistributionMessage = &sk
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			att, err := unmarshalImageMessage(raw)
			if err != nil {
				return m, err
			}
			m.ImageMessage = &att
		case num == 6 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			et, err := unmarshalExtendedText(raw)
			if err != nil {
				return m, err
			}
			m.ExtendedTextMessage = &et
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			att, err := unmarshalDocumentMessage(raw)
			if err != nil {
				return m, err
			}
			m.DocumentMessage = &att
		case num == 8 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			att, err := unmarshalAudioMessage(raw)
			if err != nil {
				return m, err
			}
			m.AudioMessage = &att
		case num == 9 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			att, err := unmarshalVideoMessage(raw)
			if err != nil {
				return m, err
			}
			m.VideoMessage = &att
		case num == 12 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			pm, err := unmarshalProtocolMessage(raw)
			if err != nil {
				return m, err
			}
			m.ProtocolMessage = &pm
		case num == 31 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			ds, err := unmarshalDeviceSentMessage(raw)
			if err != nil {
				return m, err
			}
			m.DeviceSentMessage = &ds
		case (num == 37 || num == 40 || num == 53 || num == 58) && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			inner, err := unmarshalFutureProof(raw)
			if err != nil {
				return m, err
			}
			switch num {
			case 37:
				m.ViewOnceMessage = inner
			case 40:
				m.EphemeralMessage = inner
			case 53:
				m.DocumentWithCaptionMessage = inner
			case 58:
				m.EditedMessage = inner
			}
		case num == 46 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			rm, err := unmarshalReactionMessage(raw)
			if err != nil {
				return m, err
			}
			m.ReactionMessage = &rm
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return m, err
			}
			b = b[n:]
		}
	}
	return m, nil
}

func unmarshalFutureProof(b []byte) (*Message, error) {
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return nil, err
		}
		b = b[n:]
		if num == 1 && typ == WireBytes {
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return nil, err
			}
			b = b[n:]
			inner, err := UnmarshalMessage(raw)
			if err != nil {
				return nil, err
			}
			return &inner, nil
		}
		n, err = SkipField(b, typ)
		if err != nil {
			return nil, err
		}
		b = b[n:]
	}
	return nil, nil
}

func unmarshalSKDM(b []byte) (SenderKeyDistributionMessage, error) {
	var out SenderKeyDistributionMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.GroupID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.AxolotlSenderKeyDistributionMessage = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalExtendedText(b []byte) (ExtendedTextMessage, error) {
	var out ExtendedTextMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Text = string(raw)
			b = b[n:]
		case num == 17 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			ci, err := UnmarshalContextInfo(raw)
			if err != nil {
				return out, err
			}
			out.ContextInfo = &ci
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalDeviceSentMessage(b []byte) (DeviceSentMessage, error) {
	var out DeviceSentMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.DestinationJID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			inner, err := UnmarshalMessage(raw)
			if err != nil {
				return out, err
			}
			out.Message = &inner
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Phash = string(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalReactionMessage(b []byte) (ReactionMessage, error) {
	var out ReactionMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			k, err := UnmarshalMessageKey(raw)
			if err != nil {
				return out, err
			}
			out.Key = k
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Text = string(raw)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.SenderTimestampMS = int64(v)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalProtocolMessage(b []byte) (ProtocolMessage, error) {
	var out ProtocolMessage
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			k, err := UnmarshalMessageKey(raw)
			if err != nil {
				return out, err
			}
			out.Key = &k
		case num == 2 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Type = uint32(v)
			b = b[n:]
		case num == 6 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			hsn, err := unmarshalHistorySyncNotification(raw)
			if err != nil {
				return out, err
			}
			out.HistorySyncNotification = &hsn
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			keys, err := unmarshalAppStateKeyShare(raw)
			if err != nil {
				return out, err
			}
			out.AppStateSyncKeys = append(out.AppStateSyncKeys, keys...)
		case num == 14 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			em, err := UnmarshalMessage(raw)
			if err != nil {
				return out, err
			}
			out.EditedMessage = &em
		case num == 15 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.TimestampMS = int64(v)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalHistorySyncNotification(b []byte) (HistorySyncNotification, error) {
	var out HistorySyncNotification
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.FileLength = v
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 5 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.DirectPath = string(raw)
			b = b[n:]
		case num == 6 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.SyncType = uint32(v)
			b = b[n:]
		case num == 7 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.ChunkOrder = uint32(v)
			b = b[n:]
		case num == 9 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Progress = uint32(v)
			b = b[n:]
		case num == 11 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.InitialHistBootstrapInlineBytes = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalAppStateKeyShare(b []byte) ([]AppStateSyncKey, error) {
	var out []AppStateSyncKey
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		if num == 1 && typ == WireBytes {
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			k, err := unmarshalOneAppStateKey(raw)
			if err != nil {
				return out, err
			}
			if len(k.KeyID) > 0 && len(k.KeyData) > 0 {
				out = append(out, k)
			}
		} else {
			n, err := SkipField(b, typ)
			if err != nil {
				return out, err
			}
			b = b[n:]
		}
	}
	return out, nil
}

func unmarshalOneAppStateKey(b []byte) (AppStateSyncKey, error) {
	var k AppStateSyncKey
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return k, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return k, err
			}
			b = b[n:]
			for len(raw) > 0 {
				fn, ft, m, err := ConsumeTag(raw)
				if err != nil {
					return k, err
				}
				raw = raw[m:]
				if fn == 1 && ft == WireBytes {
					id, m, err := ConsumeBytes(raw)
					if err != nil {
						return k, err
					}
					k.KeyID = cloneBytes(id)
					raw = raw[m:]
				} else {
					m, err := SkipField(raw, ft)
					if err != nil {
						return k, err
					}
					raw = raw[m:]
				}
			}
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return k, err
			}
			b = b[n:]
			for len(raw) > 0 {
				fn, ft, m, err := ConsumeTag(raw)
				if err != nil {
					return k, err
				}
				raw = raw[m:]
				switch {
				case fn == 1 && ft == WireBytes:
					kd, m, err := ConsumeBytes(raw)
					if err != nil {
						return k, err
					}
					k.KeyData = cloneBytes(kd)
					raw = raw[m:]
				case fn == 3 && ft == WireVarint:
					v, m, err := ConsumeVarint(raw)
					if err != nil {
						return k, err
					}
					k.Timestamp = int64(v)
					raw = raw[m:]
				default:
					m, err := SkipField(raw, ft)
					if err != nil {
						return k, err
					}
					raw = raw[m:]
				}
			}
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return k, err
			}
			b = b[n:]
		}
	}
	return k, nil
}

func unmarshalImageMessage(b []byte) (MediaAttachment, error) {
	var a MediaAttachment
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return a, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.URL = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Mimetype = string(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Caption = string(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.FileLength = v
			b = b[n:]
		case num == 6 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Height = uint32(v)
			b = b[n:]
		case num == 7 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Width = uint32(v)
			b = b[n:]
		case num == 8 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 9 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 11 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.DirectPath = string(raw)
			b = b[n:]
		case num == 16 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.JPEGThumbnail = cloneBytes(raw)
			b = b[n:]
		case num == 17 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			b = b[n:]
			ci, err := UnmarshalContextInfo(raw)
			if err != nil {
				return a, err
			}
			a.ContextInfo = &ci
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return a, err
			}
			b = b[n:]
		}
	}
	return a, nil
}

func unmarshalDocumentMessage(b []byte) (MediaAttachment, error) {
	var a MediaAttachment
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return a, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.URL = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Mimetype = string(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.FileLength = v
			b = b[n:]
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 8 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileName = string(raw)
			b = b[n:]
		case num == 9 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 10 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.DirectPath = string(raw)
			b = b[n:]
		case num == 17 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			b = b[n:]
			ci, err := UnmarshalContextInfo(raw)
			if err != nil {
				return a, err
			}
			a.ContextInfo = &ci
		case num == 20 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Caption = string(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return a, err
			}
			b = b[n:]
		}
	}
	return a, nil
}

func unmarshalAudioMessage(b []byte) (MediaAttachment, error) {
	var a MediaAttachment
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return a, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.URL = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Mimetype = string(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.FileLength = v
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Seconds = uint32(v)
			b = b[n:]
		case num == 6 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.PTT = v != 0
			b = b[n:]
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 8 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 9 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.DirectPath = string(raw)
			b = b[n:]
		case num == 17 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			b = b[n:]
			ci, err := UnmarshalContextInfo(raw)
			if err != nil {
				return a, err
			}
			a.ContextInfo = &ci
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return a, err
			}
			b = b[n:]
		}
	}
	return a, nil
}

func unmarshalVideoMessage(b []byte) (MediaAttachment, error) {
	var a MediaAttachment
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return a, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.URL = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Mimetype = string(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.FileLength = v
			b = b[n:]
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Seconds = uint32(v)
			b = b[n:]
		case num == 6 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.Caption = string(raw)
			b = b[n:]
		case num == 9 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Height = uint32(v)
			b = b[n:]
		case num == 10 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return a, err
			}
			a.Width = uint32(v)
			b = b[n:]
		case num == 11 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 13 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			a.DirectPath = string(raw)
			b = b[n:]
		case num == 17 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return a, err
			}
			b = b[n:]
			ci, err := UnmarshalContextInfo(raw)
			if err != nil {
				return a, err
			}
			a.ContextInfo = &ci
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return a, err
			}
			b = b[n:]
		}
	}
	return a, nil
}

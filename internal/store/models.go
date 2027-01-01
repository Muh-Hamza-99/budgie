package store

// Chat represents a 1:1 or group conversation row.
type Chat struct {
	JID                string `json:"jid"`
	Name               string `json:"name"`
	IsGroup            bool   `json:"is_group"`
	UnreadCount        int    `json:"unread_count"`
	IsPinned           bool   `json:"is_pinned"`
	IsMuted            bool   `json:"is_muted"`
	MuteEndTS          int64  `json:"mute_end_ts,omitempty"`
	IsArchived         bool   `json:"is_archived,omitempty"`
	LastMessageTS      int64  `json:"last_message_ts"`
	LastMessagePreview string `json:"last_message_preview,omitempty"`
	DraftText          string `json:"draft_text,omitempty"`
}

// Message represents a chat message row with optional media metadata.
type Message struct {
	ID                string     `json:"id"`
	ChatJID           string     `json:"chat_jid"`
	SenderJID         string     `json:"sender_jid"`
	SenderName        string     `json:"sender_name,omitempty"`
	Timestamp         int64      `json:"timestamp"`
	TextBody          string     `json:"text_body"`
	MediaType         string     `json:"media_type,omitempty"`
	MediaPath         string     `json:"media_path,omitempty"`
	MediaMime         string     `json:"media_mime,omitempty"`
	MediaSize         int64      `json:"media_size,omitempty"`
	MediaDirectPath   string     `json:"media_direct_path,omitempty"`
	MediaKey          []byte     `json:"-"`
	MediaSHA256       []byte     `json:"-"`
	MediaEncSHA256    []byte     `json:"-"`
	ReplyToID         string     `json:"reply_to_id,omitempty"`
	ReplyToSender     string     `json:"reply_to_sender,omitempty"`
	ReplyToSenderName string     `json:"reply_to_sender_name,omitempty"`
	ReplyToPreview    string     `json:"reply_to_preview,omitempty"`
	IsFromMe          bool       `json:"is_from_me"`
	Status            string     `json:"status"`
	IsDeleted         bool       `json:"is_deleted,omitempty"`
	Reactions         []Reaction `json:"reactions,omitempty"`
}

// Reaction represents an emoji reaction on a message.
type Reaction struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
	SenderJID string `json:"sender_jid"`
	Emoji     string `json:"emoji"`
	Timestamp int64  `json:"timestamp"`
}

// SearchResult represents a single FTS5 search hit.
type SearchResult struct {
	MessageID  string `json:"message_id"`
	ChatJID    string `json:"chat_jid"`
	ChatName   string `json:"chat_name"`
	SenderJID  string `json:"sender_jid"`
	SenderName string `json:"sender_name,omitempty"`
	Timestamp  int64  `json:"timestamp"`
	TextBody   string `json:"text_body"`
	Snippet    string `json:"snippet"`
	IsFromMe   bool   `json:"is_from_me"`
}

// Contact stores contact display names and LID/PN linkage.
type Contact struct {
	JID          string `json:"jid"`
	LID          string `json:"lid,omitempty"`
	PushName     string `json:"push_name,omitempty"`
	FullName     string `json:"full_name,omitempty"`
	BusinessName string `json:"business_name,omitempty"`
	UpdatedAt    int64  `json:"updated_at,omitempty"`
}

// DisplayName returns the highest-priority human label for a contact.
func (c Contact) DisplayName() string {
	switch {
	case c.FullName != "":
		return c.FullName
	case c.BusinessName != "":
		return c.BusinessName
	case c.PushName != "":
		return c.PushName
	default:
		return c.JID
	}
}

// GroupParticipant represents a member of a group chat.
type GroupParticipant struct {
	GroupJID       string `json:"group_jid"`
	ParticipantJID string `json:"participant_jid"`
	Role           string `json:"role,omitempty"`
	DisplayName    string `json:"display_name,omitempty"`
}

// DeviceRecord stores local WhatsApp companion device identity and Noise/Signal keys.
type DeviceRecord struct {
	JID              string
	LID              string
	RegistrationID   uint32
	NoisePriv        []byte
	NoisePub         []byte
	IdentityPriv     []byte
	IdentityPub      []byte
	SignedPreKeyID   uint32
	SignedPreKeyPriv []byte
	SignedPreKeyPub  []byte
	SignedPreKeySig  []byte
	ADVSecret        []byte
	ADVDetails       []byte
	ADVAccountSig    []byte
	ADVAccountSigKey []byte
	ADVDeviceSig     []byte
	PushName         string
	Platform         string
	RoutingInfo      []byte
}

// PreKeyRecord stores a one-time Signal prekey pair.
type PreKeyRecord struct {
	KeyID    uint32
	Priv     []byte
	Pub      []byte
	Uploaded bool
}

// AppStateKeyRecord stores a WhatsApp App State sync encryption key.
type AppStateKeyRecord struct {
	KeyID       []byte
	KeyData     []byte
	Timestamp   int64
	Fingerprint []byte
}

// AppStateVersion stores the version and 128-byte LTHash of an App State collection.
type AppStateVersion struct {
	Name    string
	Version uint64
	Hash    []byte
}

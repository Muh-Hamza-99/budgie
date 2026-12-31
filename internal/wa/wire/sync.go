package wire

// --- HistorySync & WebMessageInfo (WAWebProtobufsHistorySync + WAWebProtobufsWeb) ---

type HistorySync struct {
	SyncType      uint32
	Conversations []HistoryConversation
	ChunkOrder    uint32
	Progress      uint32
	Pushnames     []HistoryPushname
	LIDMappings   []HistoryLIDMapping
}

type HistoryConversation struct {
	ID            string
	Messages      []WebMessageInfo
	UnreadCount   uint32
	LastMsgTS     uint64
	Name          string
	DisplayName   string
	Archived      bool
	Pinned        uint32
	MuteEndTime   uint64
	PNJID         string
	LIDJID        string
}

type WebMessageInfo struct {
	Key              MessageKey
	Message          *Message
	MessageTimestamp uint64
	Status           uint32
	Participant      string
	PushName         string
}

type HistoryPushname struct {
	ID       string
	Pushname string
}

type HistoryLIDMapping struct {
	LID string
	PN  string
}

func UnmarshalHistorySync(b []byte) (HistorySync, error) {
	var out HistorySync
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return out, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.SyncType = uint32(v)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			conv, err := unmarshalHistoryConversation(raw)
			if err != nil {
				return out, err
			}
			out.Conversations = append(out.Conversations, conv)
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.ChunkOrder = uint32(v)
			b = b[n:]
		case num == 6 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return out, err
			}
			out.Progress = uint32(v)
			b = b[n:]
		case num == 7 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			pn, err := unmarshalHistoryPushname(raw)
			if err != nil {
				return out, err
			}
			out.Pushnames = append(out.Pushnames, pn)
		case num == 15 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			b = b[n:]
			lm, err := unmarshalHistoryLIDMapping(raw)
			if err != nil {
				return out, err
			}
			out.LIDMappings = append(out.LIDMappings, lm)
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

func unmarshalHistoryConversation(b []byte) (HistoryConversation, error) {
	var c HistoryConversation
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
			c.ID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			b = b[n:]
			// HistorySyncMsg { optional WebMessageInfo message = 1; }
			for len(raw) > 0 {
				fn, ft, m, err := ConsumeTag(raw)
				if err != nil {
					return c, err
				}
				raw = raw[m:]
				if fn == 1 && ft == WireBytes {
					wraw, m, err := ConsumeBytes(raw)
					if err != nil {
						return c, err
					}
					raw = raw[m:]
					wmi, err := UnmarshalWebMessageInfo(wraw)
					if err != nil {
						return c, err
					}
					c.Messages = append(c.Messages, wmi)
				} else {
					m, err := SkipField(raw, ft)
					if err != nil {
						return c, err
					}
					raw = raw[m:]
				}
			}
		case num == 5 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			c.LastMsgTS = v
			b = b[n:]
		case num == 6 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			c.UnreadCount = uint32(v)
			b = b[n:]
		case num == 12 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			if c.LastMsgTS == 0 {
				c.LastMsgTS = v
			}
			b = b[n:]
		case num == 13 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.Name = string(raw)
			b = b[n:]
		case num == 16 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			c.Archived = v != 0
			b = b[n:]
		case num == 24 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			c.Pinned = uint32(v)
			b = b[n:]
		case num == 25 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return c, err
			}
			c.MuteEndTime = v
			b = b[n:]
		case num == 38 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.DisplayName = string(raw)
			b = b[n:]
		case num == 39 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.PNJID = string(raw)
			b = b[n:]
		case num == 42 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return c, err
			}
			c.LIDJID = string(raw)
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

func UnmarshalWebMessageInfo(b []byte) (WebMessageInfo, error) {
	var w WebMessageInfo
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return w, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return w, err
			}
			b = b[n:]
			k, err := UnmarshalMessageKey(raw)
			if err != nil {
				return w, err
			}
			w.Key = k
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return w, err
			}
			b = b[n:]
			m, err := UnmarshalMessage(raw)
			if err != nil {
				return w, err
			}
			w.Message = &m
		case num == 3 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return w, err
			}
			w.MessageTimestamp = v
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return w, err
			}
			w.Status = uint32(v)
			b = b[n:]
		case num == 5 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return w, err
			}
			w.Participant = string(raw)
			b = b[n:]
		case num == 19 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return w, err
			}
			w.PushName = string(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return w, err
			}
			b = b[n:]
		}
	}
	return w, nil
}

func unmarshalHistoryPushname(b []byte) (HistoryPushname, error) {
	var p HistoryPushname
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return p, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			p.ID = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			p.Pushname = string(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return p, err
			}
			b = b[n:]
		}
	}
	return p, nil
}

func unmarshalHistoryLIDMapping(b []byte) (HistoryLIDMapping, error) {
	var m HistoryLIDMapping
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
			m.PN = string(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			m.LID = string(raw)
			b = b[n:]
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

// --- App State Sync wire types (WAWebProtobufsServerSync + WAWebProtobufSyncAction) ---

const (
	SyncdOpSet    uint32 = 0
	SyncdOpRemove uint32 = 1
)

type SyncdRecord struct {
	IndexMAC []byte // index.blob (1 -> 1)
	Value    []byte // value.blob (2 -> 1)
	KeyID    []byte // keyID.ID (3 -> 1)
}

type SyncdMutation struct {
	Operation uint32      // field 1 (0 = SET, 1 = REMOVE)
	Record    SyncdRecord // field 2
}

type ExternalBlobReference struct {
	MediaKey      []byte // field 1
	DirectPath    string // field 2
	FileSizeBytes uint64 // field 4
	FileSHA256    []byte // field 5
	FileEncSHA256 []byte // field 6
}

type SyncdSnapshot struct {
	Version uint64        // version.version (1 -> 1)
	Records []SyncdRecord // field 2
	MAC     []byte        // field 3
	KeyID   []byte        // keyID.ID (4 -> 1)
}

type SyncdPatch struct {
	Version           uint64                 // version.version (1 -> 1)
	Mutations         []SyncdMutation        // field 2
	ExternalMutations *ExternalBlobReference // field 3
	SnapshotMAC       []byte                 // field 4
	PatchMAC          []byte                 // field 5
	KeyID             []byte                 // keyID.ID (6 -> 1)
}

type SyncActionData struct {
	Index []byte // field 1 (JSON array string e.g. ["pin_v1","123@s.whatsapp.net"])
	Value []byte // field 2 (SyncActionValue protobuf bytes)
}

func UnmarshalSyncActionData(b []byte) (SyncActionData, error) {
	var out SyncActionData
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
			out.Index = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return out, err
			}
			out.Value = cloneBytes(raw)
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

func UnmarshalSyncdPatch(b []byte) (SyncdPatch, error) {
	var p SyncdPatch
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return p, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			b = b[n:]
			p.Version = readVersionField(raw)
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			b = b[n:]
			mut, err := unmarshalSyncdMutation(raw)
			if err != nil {
				return p, err
			}
			p.Mutations = append(p.Mutations, mut)
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			b = b[n:]
			ext, err := unmarshalExternalBlobRef(raw)
			if err != nil {
				return p, err
			}
			p.ExternalMutations = &ext
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			p.SnapshotMAC = cloneBytes(raw)
			b = b[n:]
		case num == 5 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			p.PatchMAC = cloneBytes(raw)
			b = b[n:]
		case num == 6 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return p, err
			}
			p.KeyID = readSingleBytesField(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return p, err
			}
			b = b[n:]
		}
	}
	return p, nil
}

func UnmarshalSyncdSnapshot(b []byte) (SyncdSnapshot, error) {
	var s SyncdSnapshot
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return s, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return s, err
			}
			s.Version = readVersionField(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return s, err
			}
			b = b[n:]
			rec, err := unmarshalSyncdRecord(raw)
			if err != nil {
				return s, err
			}
			s.Records = append(s.Records, rec)
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return s, err
			}
			s.MAC = cloneBytes(raw)
			b = b[n:]
		case num == 4 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return s, err
			}
			s.KeyID = readSingleBytesField(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return s, err
			}
			b = b[n:]
		}
	}
	return s, nil
}

func UnmarshalSyncdMutations(b []byte) ([]SyncdMutation, error) {
	var out []SyncdMutation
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
			m, err := unmarshalSyncdMutation(raw)
			if err != nil {
				return out, err
			}
			out = append(out, m)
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

func unmarshalSyncdMutation(b []byte) (SyncdMutation, error) {
	var m SyncdMutation
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return m, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return m, err
			}
			m.Operation = uint32(v)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return m, err
			}
			b = b[n:]
			rec, err := unmarshalSyncdRecord(raw)
			if err != nil {
				return m, err
			}
			m.Record = rec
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

func unmarshalSyncdRecord(b []byte) (SyncdRecord, error) {
	var r SyncdRecord
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return r, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return r, err
			}
			r.IndexMAC = readSingleBytesField(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return r, err
			}
			r.Value = readSingleBytesField(raw)
			b = b[n:]
		case num == 3 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return r, err
			}
			r.KeyID = readSingleBytesField(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return r, err
			}
			b = b[n:]
		}
	}
	return r, nil
}

func unmarshalExternalBlobRef(b []byte) (ExternalBlobReference, error) {
	var e ExternalBlobReference
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return e, err
		}
		b = b[n:]
		switch {
		case num == 1 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return e, err
			}
			e.MediaKey = cloneBytes(raw)
			b = b[n:]
		case num == 2 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return e, err
			}
			e.DirectPath = string(raw)
			b = b[n:]
		case num == 4 && typ == WireVarint:
			v, n, err := ConsumeVarint(b)
			if err != nil {
				return e, err
			}
			e.FileSizeBytes = v
			b = b[n:]
		case num == 5 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return e, err
			}
			e.FileSHA256 = cloneBytes(raw)
			b = b[n:]
		case num == 6 && typ == WireBytes:
			raw, n, err := ConsumeBytes(b)
			if err != nil {
				return e, err
			}
			e.FileEncSHA256 = cloneBytes(raw)
			b = b[n:]
		default:
			n, err := SkipField(b, typ)
			if err != nil {
				return e, err
			}
			b = b[n:]
		}
	}
	return e, nil
}

func readVersionField(b []byte) uint64 {
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return 0
		}
		b = b[n:]
		if num == 1 && typ == WireVarint {
			v, _, err := ConsumeVarint(b)
			if err == nil {
				return v
			}
			return 0
		}
		n, err = SkipField(b, typ)
		if err != nil {
			return 0
		}
		b = b[n:]
	}
	return 0
}

func readSingleBytesField(b []byte) []byte {
	for len(b) > 0 {
		num, typ, n, err := ConsumeTag(b)
		if err != nil {
			return nil
		}
		b = b[n:]
		if num == 1 && typ == WireBytes {
			raw, _, err := ConsumeBytes(b)
			if err == nil {
				return cloneBytes(raw)
			}
			return nil
		}
		n, err = SkipField(b, typ)
		if err != nil {
			return nil
		}
		b = b[n:]
	}
	return nil
}

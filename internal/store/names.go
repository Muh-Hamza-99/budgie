package store

import (
	"context"
	"strings"
)

// preloadNameCache loads contact names, 1:1 chat names, and own device JID/LID into memory
// so ResolveDisplayName and ResolveMentions run in O(1) without extra SQLite queries.
func (s *Store) preloadNameCache(ctx context.Context) error {
	s.mu.Lock()
	if s.jidToName == nil {
		s.jidToName = make(map[string]string, 256)
	}
	if s.userToName == nil {
		s.userToName = make(map[string]string, 256)
	}
	if s.ownUsers == nil {
		s.ownUsers = make(map[string]bool, 4)
	}
	s.mu.Unlock()

	// 1. Own device JID / LID -> resolves to "You" in mentions/senders.
	var ownJID, ownLID string
	if err := s.rdb.QueryRowContext(ctx, `SELECT jid, lid FROM wa_device WHERE id = 1`).Scan(&ownJID, &ownLID); err == nil {
		s.recordOwnDeviceLocked(ownJID, ownLID)
	}

	// 2. Contacts table (push_name, business_name, full_name).
	if rows, err := s.rdb.QueryContext(ctx, `SELECT jid, lid, push_name, full_name, business_name FROM contacts`); err == nil {
		defer rows.Close()
		s.mu.Lock()
		for rows.Next() {
			var jid, lid, pushName, fullName, bizName string
			if err := rows.Scan(&jid, &lid, &pushName, &fullName, &bizName); err != nil {
				continue
			}
			c := Contact{JID: jid, LID: lid, PushName: pushName, FullName: fullName, BusinessName: bizName}
			name := c.DisplayName()
			if name == "" || name == jid {
				continue
			}
			s.setNameLocked(jid, name, fullName != "")
			if lid != "" {
				s.setNameLocked(lid, name, fullName != "")
			}
		}
		s.mu.Unlock()
	}

	// 3. 1:1 non-group chats often carry the phone's saved contact name.
	if rows, err := s.rdb.QueryContext(ctx, `SELECT jid, name FROM chats WHERE is_group = 0 AND name <> ''`); err == nil {
		defer rows.Close()
		s.mu.Lock()
		for rows.Next() {
			var jid, name string
			if err := rows.Scan(&jid, &name); err != nil {
				continue
			}
			if name == "" || name == jid || isPlaceholderName(name) {
				continue
			}
			// Chat names from address book take precedence over plain push names.
			s.setNameLocked(jid, name, true)
		}
		s.mu.Unlock()
	}

	return nil
}

func (s *Store) recordOwnDeviceLocked(jid, lid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ownUsers == nil {
		s.ownUsers = make(map[string]bool, 4)
	}
	if u := jidUserPart(jid); u != "" {
		s.ownUsers[u] = true
	}
	if u := jidUserPart(lid); u != "" {
		s.ownUsers[u] = true
	}
}

func (s *Store) cacheContactName(c Contact) {
	name := c.DisplayName()
	if name == "" || name == c.JID || isPlaceholderName(name) {
		return
	}
	s.mu.Lock()
	s.setNameLocked(c.JID, name, c.FullName != "")
	if c.LID != "" {
		s.setNameLocked(c.LID, name, c.FullName != "")
	}
	s.mu.Unlock()
}

func (s *Store) cacheChatName(c Chat) {
	if c.IsGroup || c.Name == "" || c.Name == c.JID || isPlaceholderName(c.Name) {
		return
	}
	s.mu.Lock()
	s.setNameLocked(c.JID, c.Name, true)
	s.mu.Unlock()
}

func (s *Store) setNameLocked(jid, name string, overwrite bool) {
	if jid == "" || name == "" {
		return
	}
	if s.jidToName == nil {
		s.jidToName = make(map[string]string, 128)
	}
	if s.userToName == nil {
		s.userToName = make(map[string]string, 128)
	}
	canon := stripDeviceFromJID(jid)
	if overwrite || s.jidToName[canon] == "" || isPlaceholderName(s.jidToName[canon]) {
		s.jidToName[canon] = name
	}
	if u := jidUserPart(canon); u != "" {
		if overwrite || s.userToName[u] == "" || isPlaceholderName(s.userToName[u]) {
			s.userToName[u] = name
		}
	}
}

// ResolveDisplayName resolves a JID (PN, LID, or device JID) to its best known human name.
// Returns "You" for the local user, a contact/chat display name when known, "+<phone>" for
// unknown PN JIDs, or the bare JID if nothing better is known.
func (s *Store) ResolveDisplayName(jid string) string {
	jid = strings.TrimSpace(jid)
	if jid == "" {
		return ""
	}
	canon := stripDeviceFromJID(jid)
	user := jidUserPart(canon)

	s.mu.RLock()
	defer s.mu.RUnlock()

	if user != "" && s.ownUsers[user] {
		return "You"
	}
	if name := s.lookupNameLocked(canon, user); name != "" {
		return name
	}
	if strings.HasSuffix(canon, "@s.whatsapp.net") && isAllDigits(user) && len(user) >= 5 {
		return "+" + user
	}
	return canon
}

// ResolveMentions replaces raw WhatsApp "@<digits>" JID/LID mentions in text with "@<DisplayName>"
// whenever a matching contact, chat, or own-device identity is known.
func (s *Store) ResolveMentions(text string) string {
	if text == "" || !strings.ContainsRune(text, '@') {
		return text
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var b strings.Builder
	last := 0
	n := len(text)
	for i := 0; i < n; i++ {
		if text[i] != '@' {
			continue
		}
		// Skip email addresses (e.g. user@12345.com): require non-word char before '@'.
		if i > 0 && isEmailLocalChar(text[i-1]) {
			continue
		}
		j := i + 1
		for j < n && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		digitLen := j - (i + 1)
		if digitLen < 5 || digitLen > 20 {
			continue
		}
		// Don't match if immediately followed by a domain suffix like "@12345.com".
		if j < n && (text[j] == '.' || isASCIIAlpha(text[j])) && j+1 < n && isASCIIAlpha(text[j+1]) {
			continue
		}

		digits := text[i+1 : j]
		resolved := ""
		if s.ownUsers[digits] {
			resolved = "You"
		} else {
			resolved = s.lookupByDigitsLocked(digits)
		}
		if resolved == "" {
			continue
		}

		if b.Len() == 0 {
			b.Grow(len(text) + 32)
		}
		b.WriteString(text[last:i])
		b.WriteByte('@')
		b.WriteString(resolved)
		last = j
		i = j - 1
	}

	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func (s *Store) lookupNameLocked(canonJID, user string) string {
	if name := s.jidToName[canonJID]; name != "" && !isPlaceholderName(name) {
		return name
	}
	if pn, ok := s.lidToPN[canonJID]; ok {
		if name := s.jidToName[pn]; name != "" && !isPlaceholderName(name) {
			return name
		}
		if pu := jidUserPart(pn); pu != "" {
			if name := s.userToName[pu]; name != "" && !isPlaceholderName(name) {
				return name
			}
		}
	}
	if lid, ok := s.pnToLID[canonJID]; ok {
		if name := s.jidToName[lid]; name != "" && !isPlaceholderName(name) {
			return name
		}
		if lu := jidUserPart(lid); lu != "" {
			if name := s.userToName[lu]; name != "" && !isPlaceholderName(name) {
				return name
			}
		}
	}
	if user != "" {
		if name := s.userToName[user]; name != "" && !isPlaceholderName(name) {
			return name
		}
	}
	return ""
}

func (s *Store) lookupByDigitsLocked(digits string) string {
	if name := s.lookupNameLocked(digits+"@lid", digits); name != "" {
		return name
	}
	if name := s.lookupNameLocked(digits+"@s.whatsapp.net", digits); name != "" {
		return name
	}
	return ""
}

func stripDeviceFromJID(jid string) string {
	at := strings.IndexByte(jid, '@')
	if at < 0 {
		return jid
	}
	user := jid[:at]
	server := jid[at:]
	if colon := strings.IndexByte(user, ':'); colon >= 0 {
		user = user[:colon]
	}
	if dot := strings.IndexByte(user, '.'); dot >= 0 {
		user = user[:dot]
	}
	return user + server
}

func jidUserPart(jid string) string {
	if jid == "" {
		return ""
	}
	if at := strings.IndexByte(jid, '@'); at >= 0 {
		jid = jid[:at]
	}
	if colon := strings.IndexByte(jid, ':'); colon >= 0 {
		jid = jid[:colon]
	}
	if dot := strings.IndexByte(jid, '.'); dot >= 0 {
		jid = jid[:dot]
	}
	return jid
}

func isPlaceholderName(name string) bool {
	return strings.ContainsRune(name, '∙')
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isEmailLocalChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '+' || b == '-'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

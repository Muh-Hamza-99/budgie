package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "budgie.db")
	s, err := Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestChatsMessagesReactionsAndFTS5(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if err := s.UpsertChat(ctx, Chat{JID: "15550001@s.whatsapp.net", Name: "Alice Smith", IsPinned: true}); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}
	if err := s.UpsertChat(ctx, Chat{JID: "15550002@s.whatsapp.net", Name: "Bob Jones"}); err != nil {
		t.Fatalf("UpsertChat: %v", err)
	}

	if err := s.UpsertMessage(ctx, Message{
		ID:        "m1",
		ChatJID:   "15550001@s.whatsapp.net",
		SenderJID: "15550001@s.whatsapp.net",
		Timestamp: 1700000100,
		TextBody:  "Let's grab espresso tomorrow morning!",
	}, true); err != nil {
		t.Fatalf("UpsertMessage: %v", err)
	}

	// Verify reaction upsert + delete.
	if err := s.UpsertReaction(ctx, Reaction{
		ChatJID: "15550001@s.whatsapp.net", MessageID: "m1", SenderJID: "me@s.whatsapp.net", Emoji: "☕", Timestamp: 1700000105,
	}); err != nil {
		t.Fatalf("UpsertReaction: %v", err)
	}

	msgs, err := s.ListMessages(ctx, "15550001@s.whatsapp.net", 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ListMessages = %d, err = %v", len(msgs), err)
	}
	if len(msgs[0].Reactions) != 1 || msgs[0].Reactions[0].Emoji != "☕" {
		t.Fatalf("unexpected reactions: %+v", msgs[0].Reactions)
	}

	// Status upgrades monotonically: sent -> delivered -> read, never downgraded.
	if err := s.UpdateMessageStatus(ctx, "15550001@s.whatsapp.net", "m1", "read"); err != nil {
		t.Fatalf("UpdateMessageStatus: %v", err)
	}
	if err := s.UpdateMessageStatus(ctx, "15550001@s.whatsapp.net", "m1", "delivered"); err != nil {
		t.Fatalf("UpdateMessageStatus downgrade: %v", err)
	}
	gotMsg, err := s.GetMessageByID(ctx, "m1")
	if err != nil || gotMsg.Status != "read" {
		t.Fatalf("status = %q, want read (err=%v)", gotMsg.Status, err)
	}

	// FTS5 search hit.
	hits, err := s.SearchMessages(ctx, "espresso", "", 10)
	if err != nil || len(hits) != 1 || hits[0].MessageID != "m1" {
		t.Fatalf("SearchMessages = %+v, err = %v", hits, err)
	}

	// FTS5 update trigger.
	if err := s.UpsertMessage(ctx, Message{
		ID: "m1", ChatJID: "15550001@s.whatsapp.net", Timestamp: 1700000100, TextBody: "Let's grab matcha instead",
	}, false); err != nil {
		t.Fatalf("update msg: %v", err)
	}
	if hits, _ := s.SearchMessages(ctx, "espresso", "", 10); len(hits) != 0 {
		t.Fatalf("expected old term gone from FTS5, got %+v", hits)
	}
	if hits, _ := s.SearchMessages(ctx, "matcha", "", 10); len(hits) != 1 {
		t.Fatalf("expected updated term in FTS5, got %+v", hits)
	}

	// FTS5 delete trigger.
	if err := s.DeleteMessage(ctx, "15550001@s.whatsapp.net", "m1"); err != nil {
		t.Fatalf("DeleteMessage: %v", err)
	}
	if hits, _ := s.SearchMessages(ctx, "matcha", "", 10); len(hits) != 0 {
		t.Fatalf("expected deleted msg gone from FTS5, got %+v", hits)
	}
}

func TestFuzzyResolveChatAndAmbiguity(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	_ = s.UpsertChat(ctx, Chat{JID: "1@s.whatsapp.net", Name: "Alice Alpha", LastMessageTS: 100})
	_ = s.UpsertChat(ctx, Chat{JID: "2@s.whatsapp.net", Name: "Alice Beta", LastMessageTS: 200})
	_ = s.UpsertChat(ctx, Chat{JID: "3@s.whatsapp.net", Name: "Mom", LastMessageTS: 300})

	c, err := s.ResolveChat(ctx, "mom")
	if err != nil || c.JID != "3@s.whatsapp.net" {
		t.Fatalf("ResolveChat(mom) = %+v, err=%v", c, err)
	}

	_, err = s.ResolveChat(ctx, "Alice")
	var amb *AmbiguousMatchError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatalf("expected AmbiguousMatchError with 2 candidates, got %v", err)
	}
}

func TestCryptoReposAndLIDCache(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	dev := DeviceRecord{
		JID:            "1555999@s.whatsapp.net",
		LID:            "999888@lid",
		RegistrationID: 4242,
		NoisePub:       []byte{1, 2, 3},
		IdentityPub:    []byte{4, 5, 6},
	}
	if err := s.SaveDevice(ctx, dev); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}
	got, err := s.LoadDevice(ctx)
	if err != nil || got.JID != dev.JID || got.RegistrationID != 4242 {
		t.Fatalf("LoadDevice = %+v, err=%v", got, err)
	}

	if err := s.PutSession(ctx, "15550001.0", []byte("session-bytes")); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	sess, err := s.GetSession(ctx, "15550001.0")
	if err != nil || string(sess) != "session-bytes" {
		t.Fatalf("GetSession = %q, err=%v", sess, err)
	}

	if err := s.PutLIDMapping(ctx, "12345@lid", "15550001@s.whatsapp.net"); err != nil {
		t.Fatalf("PutLIDMapping: %v", err)
	}
	if pn, ok := s.ResolvePNFromLID("12345@lid"); !ok || pn != "15550001@s.whatsapp.net" {
		t.Fatalf("ResolvePNFromLID = %q, %v", pn, ok)
	}
}

func TestWALConcurrentWritersAndReaders(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	_ = s.UpsertChat(ctx, Chat{JID: "g1@g.us", Name: "Engineering", IsGroup: true})

	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	// Sustained writer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 150; i++ {
			err := s.UpsertMessage(ctx, Message{
				ID:        fmt.Sprintf("w-%d", i),
				ChatJID:   "g1@g.us",
				SenderJID: "u1@s.whatsapp.net",
				Timestamp: int64(1700000000 + i),
				TextBody:  fmt.Sprintf("concurrent deploy message number %d", i),
			}, true)
			if err != nil {
				errCh <- fmt.Errorf("write %d: %w", i, err)
				return
			}
		}
	}()

	// 10 concurrent readers.
	for r := 0; r < 10; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if _, err := s.ListChats(ctx, false, 20); err != nil {
					errCh <- fmt.Errorf("ListChats: %w", err)
					return
				}
				if _, err := s.SearchMessages(ctx, "deploy", "", 10); err != nil {
					errCh <- fmt.Errorf("SearchMessages: %w", err)
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestFTS5LatencyAt50KMessages(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 50k FTS5 latency test in short mode")
	}
	ctx := context.Background()
	s := openTestStore(t)

	const total = 50000
	chats := []Chat{{JID: "bench@g.us", Name: "Bench Group", IsGroup: true}}
	msgs := make([]Message, 0, total)
	for i := 0; i < total; i++ {
		body := fmt.Sprintf("general chat message number %d discussing roadmap and release schedule", i)
		if i == 25000 || i == 49123 {
			body = fmt.Sprintf("urgent cockatoo budgie protocol benchmark needle_%d confirmed", i)
		}
		msgs = append(msgs, Message{
			ID:        fmt.Sprintf("b-%d", i),
			ChatJID:   "bench@g.us",
			SenderJID: "u@s.whatsapp.net",
			Timestamp: int64(1700000000 + i),
			TextBody:  body,
		})
	}

	if err := s.BatchIngestMessages(ctx, chats, msgs); err != nil {
		t.Fatalf("BatchIngestMessages: %v", err)
	}

	start := time.Now()
	hits, err := s.SearchMessages(ctx, "budgie protocol", "", 20)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchMessages: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	t.Logf("FTS5 search over %d messages took %v", total, elapsed)
	if elapsed > 50*time.Millisecond {
		t.Fatalf("FTS5 search too slow: %v", elapsed)
	}
}

func TestDisplayNameAndMentionResolution(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "names.db")
	s, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	// Own device JID + LID.
	if err := s.SaveDevice(ctx, DeviceRecord{
		JID: "16477866598:18@s.whatsapp.net",
		LID: "42786799780095:18@lid",
	}); err != nil {
		t.Fatalf("SaveDevice: %v", err)
	}

	// Contact stored by PN, mapped to LID; another stored directly by LID.
	_ = s.UpsertContact(ctx, Contact{JID: "16473893549@s.whatsapp.net", PushName: "Fatima Qureshi"})
	_ = s.PutLIDMapping(ctx, "142726075003086@lid", "16473893549@s.whatsapp.net")
	_ = s.UpsertContact(ctx, Contact{JID: "252681683779709@lid", PushName: "Shahzeb Shahid"})
	_ = s.UpsertChat(ctx, Chat{JID: "120363001@g.us", Name: "Family", IsGroup: true})
	_ = s.UpsertMessage(ctx, Message{
		ID:            "M-1",
		ChatJID:       "120363001@g.us",
		SenderJID:     "142726075003086@lid",
		ReplyToID:     "M-0",
		ReplyToSender: "252681683779709@lid",
		ReplyToPreview: "hey @42786799780095",
		Timestamp:     1700000100,
		TextBody:      "happy birthday @42786799780095 and @252681683779709, cc test@142726075003086.com @142726075003086!",
	}, false)

	// Re-open in read-only mode to verify preloadNameCache on fresh opens too.
	ro, err := OpenReadOnly(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	if got := ro.ResolveDisplayName("14165872425@s.whatsapp.net"); got != "+14165872425" {
		t.Fatalf("unknown PN format = %q, want +14165872425", got)
	}

	msgs, err := ro.ListMessages(ctx, "120363001@g.us", 10, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ListMessages: %+v err=%v", msgs, err)
	}
	m := msgs[0]
	if m.SenderName != "Fatima Qureshi" {
		t.Fatalf("SenderName = %q, want Fatima Qureshi", m.SenderName)
	}
	if m.ReplyToSenderName != "Shahzeb Shahid" {
		t.Fatalf("ReplyToSenderName = %q, want Shahzeb Shahid", m.ReplyToSenderName)
	}
	if m.ReplyToPreview != "hey @You" {
		t.Fatalf("ReplyToPreview = %q, want 'hey @You'", m.ReplyToPreview)
	}
	wantBody := "happy birthday @You and @Shahzeb Shahid, cc test@142726075003086.com @Fatima Qureshi!"
	if m.TextBody != wantBody {
		t.Fatalf("TextBody = %q\nwant      %q", m.TextBody, wantBody)
	}
}

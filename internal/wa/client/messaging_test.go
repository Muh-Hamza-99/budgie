package client

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"budgie/internal/store"
	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/media"
	"budgie/internal/wa/signal"
	"budgie/internal/wa/types"
	"budgie/internal/wa/wire"
)

func TestDecryptIncomingPreKeyAndGroupMessages(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "msg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Create receiver client (Bob) and sender identity (Alice).
	bobCli, err := New(ctx, Options{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	bobCli.device.JID = types.NewADJID("15550002", types.WhatsAppDomain, 1)
	_ = st.SaveDevice(ctx, bobCli.device.ToRecord())

	aliceDev, err := NewFreshDevice()
	if err != nil {
		t.Fatal(err)
	}
	aliceLocal := signal.LocalIdentity{
		RegistrationID: aliceDev.RegistrationID,
		IdentityKey:    aliceDev.IdentityKey,
		SignedPreKeyID: aliceDev.SignedPreKeyID,
		SignedPreKey:   aliceDev.SignedPreKey,
	}

	bobBundle := signal.PreKeyBundle{
		RegistrationID:  bobCli.device.RegistrationID,
		IdentityKey:     bobCli.device.IdentityKey.Pub,
		SignedPreKeyID:  bobCli.device.SignedPreKeyID,
		SignedPreKey:    bobCli.device.SignedPreKey.Pub,
		SignedPreKeySig: bobCli.device.SignedPreKeySig,
	}
	aliceSess, err := signal.InitSessionFromBundle(aliceLocal, bobBundle)
	if err != nil {
		t.Fatal(err)
	}

	// Alice creates a group SenderKey and sends SKDM inside a 1:1 pkmsg, then sends a group skmsg.
	aliceSK, skDist, err := signal.CreateSenderKey()
	if err != nil {
		t.Fatal(err)
	}
	groupJID := types.NewJID("120363999", types.GroupServer)
	aliceJID := types.NewJID("15550001", types.DefaultUserServer)

	encType, pkCT, err := aliceSess.Encrypt(signal.PadMessage((&wire.Message{
		Conversation: "hello bob from alice",
		SenderKeyDistributionMessage: &wire.SenderKeyDistributionMessage{
			GroupID:                             groupJID.String(),
			AxolotlSenderKeyDistributionMessage: skDist.Marshal(),
		},
	}).Marshal()))
	if err != nil || encType != "pkmsg" {
		t.Fatalf("alice encrypt: %q %v", encType, err)
	}

	var got []EventMessage
	bobCli.AddEventHandler(func(evt any) {
		if m, ok := evt.(EventMessage); ok {
			got = append(got, m)
		}
	})

	// Feed 1:1 pkmsg stanza into Bob.
	bobCli.decryptAndDispatchMessage(ctx, &waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":     "MSG-1",
			"from":   aliceJID,
			"t":      "1700000500",
			"notify": "Alice",
		},
		Content: []waBinary.Node{{
			Tag:     "enc",
			Attrs:   waBinary.Attrs{"v": "2", "type": "pkmsg"},
			Content: pkCT,
		}},
	})

	if len(got) != 1 || got[0].Message.ExtractText() != "hello bob from alice" {
		t.Fatalf("1:1 decrypted events = %+v", got)
	}

	// Now feed a group skmsg stanza encrypted by Alice's SenderKey.
	skCT, err := aliceSK.GroupEncrypt(signal.PadMessage((&wire.Message{
		Conversation: "hello group!",
	}).Marshal()))
	if err != nil {
		t.Fatal(err)
	}
	bobCli.decryptAndDispatchMessage(ctx, &waBinary.Node{
		Tag: "message",
		Attrs: waBinary.Attrs{
			"id":          "MSG-2",
			"from":        groupJID,
			"participant": aliceJID,
			"t":           "1700000510",
		},
		Content: []waBinary.Node{{
			Tag:     "enc",
			Attrs:   waBinary.Attrs{"v": "2", "type": "skmsg"},
			Content: skCT,
		}},
	})

	if len(got) != 2 || got[1].ChatJID.String() != groupJID.String() || got[1].Message.ExtractText() != "hello group!" {
		t.Fatalf("group decrypted events = %+v", got)
	}
}

func TestHistorySyncDecodeAndBatchIngest(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "hist.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Build a minimal HistorySync protobuf with 1 conversation + 1 message + 1 LID mapping.
	msgBytes := (&wire.Message{Conversation: "synced from phone history"}).Marshal()
	var wmi []byte
	wmi = wire.AppendBytes(wmi, 1, (wire.MessageKey{RemoteJID: "1555123@s.whatsapp.net", ID: "H-1", FromMe: false, HasFromMe: true}).Marshal())
	wmi = wire.AppendBytes(wmi, 2, msgBytes)
	wmi = wire.AppendUint64(wmi, 3, 1700000900)
	wmi = wire.AppendUint32(wmi, 4, 4) // READ

	var hsm []byte
	hsm = wire.AppendBytes(hsm, 1, wmi)

	var conv []byte
	conv = wire.AppendString(conv, 1, "1555123@s.whatsapp.net")
	conv = wire.AppendBytes(conv, 2, hsm)
	conv = wire.AppendUint64(conv, 5, 1700000900)
	conv = wire.AppendUint32(conv, 6, 2)
	conv = wire.AppendString(conv, 13, "Mom")
	conv = wire.AppendUint32(conv, 24, 1) // pinned

	var lidMap []byte
	lidMap = wire.AppendString(lidMap, 1, "777888")
	lidMap = wire.AppendString(lidMap, 2, "1555123")

	var hsRaw []byte
	hsRaw = wire.AppendUint32(hsRaw, 1, 0) // INITIAL_BOOTSTRAP
	hsRaw = wire.AppendBytes(hsRaw, 2, conv)
	hsRaw = wire.AppendBytes(hsRaw, 15, lidMap)

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(hsRaw)
	_ = zw.Close()

	decoded, err := DecodeHistorySyncBlob(zbuf.Bytes())
	if err != nil {
		t.Fatalf("DecodeHistorySyncBlob: %v", err)
	}
	cc, mc, err := IngestHistorySync(ctx, st, decoded)
	if err != nil || cc != 1 || mc != 1 {
		t.Fatalf("IngestHistorySync = (%d, %d, %v)", cc, mc, err)
	}

	c, err := st.ResolveChat(ctx, "Mom")
	if err != nil || !c.IsPinned || c.UnreadCount != 2 {
		t.Fatalf("resolved chat = %+v, err=%v", c, err)
	}
	hits, err := st.SearchMessages(ctx, "phone history", "", 5)
	if err != nil || len(hits) != 1 || hits[0].MessageID != "H-1" {
		t.Fatalf("FTS5 hits after history sync = %+v, err=%v", hits, err)
	}
	if pn, ok := st.ResolvePNFromLID("777888@lid"); !ok || pn != "1555123@s.whatsapp.net" {
		t.Fatalf("LID mapping missing: %q %v", pn, ok)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStreamingMediaUploadAndDownloadHTTP(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var uploadedBlob []byte
	httpCli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.Method {
			case http.MethodPost:
				uploadedBlob, _ = io.ReadAll(r.Body)
				body, _ := json.Marshal(map[string]string{
					"url":         "https://mmg.test/dl/item1",
					"direct_path": "/dl/item1",
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			case http.MethodGet:
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(uploadedBlob)),
					Header:     make(http.Header),
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
		}),
	}

	cli, err := New(ctx, Options{Store: st, HTTPClient: httpCli})
	if err != nil {
		t.Fatal(err)
	}

	// Create a 1 MiB random file to upload & download via constant-memory streaming.
	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "photo.jpg")
	orig := make([]byte, 1<<20)
	_, _ = rand.Read(orig)
	if err := os.WriteFile(srcPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}

	up, err := cli.UploadMediaFileToBase(ctx, srcPath, media.MediaImage, "https://mmg.test", "test-auth")
	if err != nil {
		t.Fatalf("UploadMediaFileToBase: %v", err)
	}
	if up.FileLength != uint64(len(orig)) || up.DirectPath != "/dl/item1" {
		t.Fatalf("unexpected upload result: %+v", up)
	}

	dstPath := filepath.Join(tmpDir, "downloaded.jpg")
	if err := cli.DownloadMediaURLToFile(ctx, up.URL, up.MediaKey, up.FileSHA256, up.FileEncSHA256, media.MediaImage, dstPath); err != nil {
		t.Fatalf("DownloadMediaURLToFile: %v", err)
	}
	got, err := os.ReadFile(dstPath)
	if err != nil || !bytes.Equal(got, orig) {
		t.Fatalf("downloaded file mismatch (err=%v, len=%d)", err, len(got))
	}
}

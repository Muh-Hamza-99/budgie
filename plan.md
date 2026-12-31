# Budgie Implementation Plan

**Budgie (`budgie`)** is a local-first, daemonized WhatsApp CLI and TUI built from scratch in Go, implementing the WhatsApp Multi-Device Web API natively (using `./whatsmeow` strictly as a code/protocol reference, with zero runtime dependency on it).

---

## Core Architectural Decisions & Optimizations

1. **From-Scratch WhatsApp Multi-Device Stack**: Zero dependency on `go.mau.fi/whatsmeow`. Every protocol layer (JIDs, Binary XML, lean protobuf wire codecs, WebSocket framing, `Noise_XX_25519_AESGCM_SHA256`, Signal E2EE + Sender Keys, Companion ADV QR pairing, History Sync, App State LTHash, and Streaming Media crypto) is built cleanly for Budgie.
2. **Zero-Reflection `protowire` Codecs**: Hand-crafted wire codecs built on `google.golang.org/protobuf/encoding/protowire` instead of dozens of generated protobuf packages — eliminating megabytes of `protoreflect` descriptor overhead to keep cold CLI startup **<50ms** and daemon idle RSS **<40 MB**.
3. **Pure-Go SQLite (`modernc.org/sqlite`) Dual-Pool WAL + FTS5**: Zero CGO (`CGO_ENABLED=0`), built-in FTS5, single-writer pool (`MaxOpenConns(1)`, WAL, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`) + concurrent read-only pool (`mode=ro`) at `~/.local/share/budgie/budgie.db`.
4. **NDJSON over Unix Domain Socket (`0600`)**: Fast, zero-codegen newline-delimited JSON framing over `$XDG_RUNTIME_DIR/budgie.sock` (secure `0700` fallback on macOS when unset) for request/response RPCs and live event streaming (`budgie tail --json` and TUI updates).
5. **Pooled Hot-Path Buffers (`sync.Pool`)**: Reuse Binary XML buffers, `zlib.Reader` instances, and Noise AES-GCM frame buffers to minimize allocations and GC churn.
6. **Unified LID ↔ PN Canonicalization + Session LRU**: First-class Phone-Number (`@s.whatsapp.net`) / Linked-ID (`@lid`) mapping and an in-memory write-through LRU cache for Signal sessions & group sender keys.
7. **True Zero-Buffer Streaming Media**: Encrypt/decrypt directly through `io.Reader`/file streams into `~/.cache/budgie/media/` with TTL eviction.
8. **Account Safety**: Strict sequential outbound send queue with randomized human-like jitter (300–900ms), per-chat ordering, and deliberate omission of any bulk/broadcast blast commands.

---

## Sequenced Implementation & Verification Steps

### Phase 1 — Foundation & Pure-Go Storage

#### Step 1: Project Scaffold, Config/Paths & CLI Skeleton
- **Deliverables**:
  - Standalone Go module `budgie` (`go.mod`, zero dependency on `whatsmeow`).
  - XDG path resolver (`internal/config`): DB (`~/.local/share/budgie/budgie.db`), media cache (`~/.cache/budgie/media/`), socket (`$XDG_RUNTIME_DIR/budgie.sock`, with secure macOS fallback), enforcing `0700` dirs / `0600` files.
  - Root CLI skeleton (`cmd/budgie`) with global flags (`--json`, `--db`, `--socket`) and automatic TTY/ANSI detection.
- **Verification**:
  - Unit tests for XDG overrides, macOS fallback paths, permission bits, and TTY vs non-TTY output.
  - `CGO_ENABLED=0 go build ./cmd/budgie` succeeds cleanly.

#### Step 2: Pure-Go SQLite Schema, Dual-Pool WAL, Crypto Store & FTS5
- **Deliverables**:
  - `internal/store` powered by `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0`) with versioned migrations.
  - **Protocol tables**: `wa_device`, `wa_identities`, `wa_prekeys`, `wa_sessions`, `wa_sender_keys`, `wa_app_state_keys`, `wa_app_state_versions`, `wa_lid_map`, `wa_device_list_cache`.
  - **Application tables**: `chats`, `messages` (including nullable lazy-media metadata columns: `media_mime`, `media_size`, `direct_path`, `media_key`, `file_sha256`, `file_enc_sha256`), `reactions`, `contacts`, `group_participants`, and `messages_fts` (FTS5 `unicode61` + `INSERT`/`UPDATE`/`DELETE` sync triggers).
  - Repository layer: transactional batch ingestion, fuzzy chat/contact resolver, paginated message queries (`--limit`, `--since`), per-chat drafts, FTS5 search with snippets, and an LRU-cached Signal store adapter.
- **Verification**:
  - Concurrency test: 1 sustained writer + 10 concurrent readers under `-race` with zero `SQLITE_BUSY` failures.
  - FTS5 trigger sync tests (insert, edit, delete, special-character queries).
  - Benchmark: 50,000 synthetic messages → `Search()` **<10ms** (p95), `ListChats()` **<5ms**.

---

### Phase 2 — From-Scratch WhatsApp Multi-Device Protocol Stack

#### Step 3: JID Types, Binary XML Codec & Lean `protowire` Schemas
- **Reference**: `whatsmeow/types/jid.go`, `whatsmeow/binary/*`, `whatsmeow/proto/{waWa6,waCert,waAdv,waCompanionReg,waE2E,waHistorySync,waServerSync,waSyncAction,waWeb}`.
- **Deliverables**:
  - `internal/wa/types`: Lightweight `JID` (user, agent, device, server, AD/LID helpers) and core event/message structs.
  - `internal/wa/binary`: Complete WhatsApp Binary XML encoder/decoder (single/double-byte token tables, packed nibble/hex strings, standard/AD/LID JID tokens, zlib `0x02` frame unpacking) with `sync.Pool` buffer & `zlib.Reader` reuse.
  - `internal/wa/wire`: Minimal `protowire`-based marshalers/unmarshalers for Handshake (`ClientHello`/`ServerHello`/`ClientFinish`/`ClientPayload`), Noise Certs, ADV device identity, Companion Props, E2E messages, HistorySync, and AppState sync payloads.
- **Verification**:
  - Round-trip property & fuzz tests for Binary XML (all token ranges, nibbles, hex, nested nodes, JID types, zlib frames) and every `protowire` message type.
  - Wire-compatibility golden vectors verified against `whatsmeow`'s exact wire encoding.

#### Step 4: WebSocket Framing & `Noise_XX_25519_AESGCM_SHA256` Transport
- **Reference**: `whatsmeow/socket/*`, `whatsmeow/handshake.go`.
- **Deliverables**:
  - `internal/wa/transport`:
    - Pure-Go WebSocket dialer (`wss://web.whatsapp.com/ws/chat`, `Origin: https://web.whatsapp.com`) + 3-byte big-endian length-prefixed framing (`WA\x06\x03` header + optional edge routing header).
    - Complete `Noise_XX_25519_AESGCM_SHA256` state machine using Go stdlib (`crypto/ecdh`, `crypto/aes`, `crypto/cipher`, `crypto/sha256`, `golang.org/x/crypto/hkdf`) and independent read/write AES-256-GCM cipher states with monotonic 64-bit nonces.
    - WhatsApp server certificate chain verification (`NoiseCertificate` intermediate + leaf signature check against `WACertPubKey`).
    - Stanza IQ request/response correlator (by stanza `id`) and keepalive ping/pong monitor (`xmlns="w:p"`).
- **Verification**:
  - In-process loopback mock Noise_XX server test: full 3-message handshake, valid/invalid cert rejection, bidirectional encrypted Binary XML exchange, nonce progression, and disconnect handling under `-race`.

#### Step 5: From-Scratch Signal Protocol Engine (XEdDSA, X3DH, Double Ratchet & Sender Keys)
- **Reference**: `whatsmeow/store/signal.go`, `whatsmeow/message.go`, `whatsmeow/send.go`, Signal Protocol spec.
- **Deliverables**:
  - `internal/wa/signal`:
    - **Curve25519 & XEdDSA** (`filippo.io/edwards25519` + `crypto/ecdh`): Montgomery ↔ Edwards conversion, XEdDSA signing & verification.
    - **X3DH & Double Ratchet**: `PreKeyWhisperMessage` (v3) and `WhisperMessage` (v3) wire codecs, HKDF-SHA256 + HMAC-SHA256 ratchets, AES-256-CBC + truncated 8-byte HMAC-SHA256 MAC, bounded skipped-message-key store.
    - **Group Sender Keys**: `SenderKeyDistributionMessage` and `SenderKeyMessage` (chain ratchet + XEdDSA signature).
    - **WhatsApp E2E Padding**: PKCS#7-style random-length padding (`padMessage`/`unpadMessage`).
- **Verification**:
  - Signal/XEdDSA cryptographic test vectors.
  - Full Alice ↔ Bob 1:1 conversation tests (initial `PreKeyWhisperMessage`, multi-turn ratchet, out-of-order/dropped messages, SQLite reload) and 5-member group `SenderKey` tests.
  - Exact byte-layout wire verification (version byte `0x33`, protobuf tags, 8-byte MAC).

#### Step 6: Companion QR Pairing (ADV), PreKey Management & Live Connection Loop
- **Reference**: `whatsmeow/pair.go`, `whatsmeow/qrchan.go`, `whatsmeow/prekeys.go`, `whatsmeow/connectionevents.go`, `whatsmeow/store/clientpayload.go`.
- **Deliverables**:
  - `internal/wa/client`:
    - Unauthenticated pairing handshake (`ClientPayload` with `DevicePairingRegistrationData`).
    - `pair-device` IQ handler emitting rotating QR payloads (`ref,noisePub,identityPub,advSecret`), `pair-success` IQ verification (`ADVSignedDeviceIdentityHMAC` + XEdDSA signatures), `pair-device-sign` reply, and durable key persistence.
    - Authenticated reconnect handshake, automatic signed & one-time PreKey upload (`encrypt` IQ), low-prekey replenishment.
    - Connection state machine: exponential backoff auto-reconnect, `stream:error` handling (515 restart, 401 logged out, stream replaced, temporary ban).
- **Verification**:
  - Mock-server integration test exercising QR pairing → ADV signature verify → `515` restart → authenticated reconnect → PreKey upload.
  - Opt-in live smoke test (`//go:build livewa`) for real WhatsApp QR pairing and reconnect.

#### Step 7: Messaging Engine, Groups, History Sync, App State (LTHash) & Streaming Media Crypto
- **Reference**: `whatsmeow/message.go`, `whatsmeow/send.go`, `whatsmeow/receipt.go`, `whatsmeow/group.go`, `whatsmeow/appstate/*`, `whatsmeow/download-to-file.go`, `whatsmeow/upload.go`, `whatsmeow/presence.go`.
- **Deliverables**:
  - Incoming `<message>` decryption (`pkmsg`, `msg`, `skmsg`), retry receipts, durable `<ack>` after SQLite commit, delivery/read receipts, `<chatstate>` typing indicators.
  - Outgoing 1:1 & group messages: `usync` device-list discovery & caching, PreKey bundle fetch (`encrypt` IQ), per-device + self-companion encryption, `phash` calculation, group metadata (`w:g2`) + Sender Key distribution, replies, reactions, `MarkRead`.
  - **History Sync**: Decrypt & zlib-inflate `HistorySyncNotification` chunks → single-transaction batched DB ingestion.
  - **App State Sync (`internal/wa/appstate`)**: LTHash (128-byte HKDF-SHA256) verification + AES-CBC/HMAC snapshot & patch decoding for contacts, push names, pins, mutes, archives, and read state.
  - **Streaming Media Crypto (`internal/wa/media`)**: `media_conn` IQ cache + streaming HKDF-SHA256 / AES-256-CBC / 10-byte HMAC upload & download directly to/from files.
- **Verification**:
  - Offline integration tests with mock server covering 1:1 & group send/receive, receipts, HistorySync batch ingestion, App State LTHash verification, and streaming media encrypt/decrypt round-trips on large files.

---

### Phase 3 — Daemon, NDJSON IPC, Safety Queue & Core CLI (v0.1)

#### Step 8: NDJSON Unix Socket IPC, Daemon Lifecycle & Rate-Limited Outbound Queue
- **Deliverables**:
  - `internal/ipc`: NDJSON framing over Unix domain socket (`0600`, stale-socket detection & cleanup) with request/response RPCs and live event push streaming.
  - `internal/sendqueue`: Strict sequential outbound queue with randomized human-like jitter (300–900ms), per-chat ordering, transient-error retry, and no broadcast/blast APIs.
  - `internal/daemon`: Owns `wa.Client`, SQLite writer, event ingestion pipeline, pub/sub hub, rotating logs, graceful shutdown, transparent auto-spawn from `budgie`, and service file generators (`launchd` plist on macOS, `systemd --user` unit on Linux).
- **Verification**:
  - Integration tests with mock backend: `0600` socket permissions, concurrent RPCs, pub/sub fan-out, queue ordering + jitter bounds, stale-socket recovery, `start/stop/status` lifecycle, and `plutil -lint` on generated `launchd` plist.
  - Latency benchmark: Cold CLI round-trip against warm daemon **<50ms**.

#### Step 9: Complete CLI Interface (`budgie`)
- **Deliverables**:
  - `budgie auth login` (compact UTF-8 half-block QR), `budgie auth status`, `budgie auth logout`
  - `budgie daemon start|stop|status|logs|install`
  - `budgie chats list [--unread] [--limit N] [--json]`
  - `budgie messages list <chat-query> [--limit N] [--since <duration>] [--json]`
  - `budgie search <query> [--chat <name>] [--limit N] [--json]`
  - `budgie tail [--chat <name>] [--json]` (line-buffered NDJSON stream)
  - `budgie send <chat-query> "<message>"` (plus `stdin` piping & `--file <path> [--caption "..."]`)
  - `budgie react <message-id> <emoji>`, `budgie reply <message-id> "<text>"`, `budgie read <chat-query>`
  - Ambiguous fuzzy chat match exits non-zero with ranked candidate suggestions.
- **Verification**:
  - Subprocess E2E test suite against test daemon + fake WA backend covering every command in human & `--json` modes, `stdin` piping, `--file` upload, `tail` streaming, ambiguous-match rejection, ANSI stripping on non-TTY, and **<50ms** cold CLI latency.

---

### Phase 4 — Interactive TUI, Media UX, Notifications & Hardening (v0.2 + v0.3)

#### Step 10: Bubble Tea + Lip Gloss 3-Pane Adaptive TUI Shell
- **Deliverables**:
  - `internal/tui` launched via bare `budgie` or `budgie tui`.
  - Adaptive 3-pane layout: Left sidebar (~28%, collapses to toggleable overlay `<90` cols), Main timeline (~72%), Bottom composer bar.
  - Live NDJSON IPC subscription feeding Bubble Tea updates (incoming messages, ticks, typing indicators, unread badges, connection status).
  - Vim navigation (`j`/`k`, `g`/`G`, `Enter`/`l`) and focus cycling (`Tab`, `h`/`l`).
- **Verification**:
  - Headless Bubble Tea model/view tests across narrow (`80x24`) and wide (`140x40`) viewports, focus transitions, Vim bindings, and live event handling.

#### Step 11: Rich Timeline, Multi-Line Composer & Fuzzy/Search Overlays
- **Deliverables**:
  - Timeline: sender grouping, reply quote previews, aggregated reactions, delivery ticks (`✓`, `✓✓`), inline media chips (`[Image: 1.4 MB · press 'o' to view]`).
  - Actions: `r` (reply banner), `e` (reaction picker), `y` (yank via OSC 52 + clipboard fallback), read receipts.
  - Composer: multi-line (`Enter` send / `Alt+Enter` newline), per-chat draft persistence (`chats.draft_text`), group `@` mention autocomplete.
  - Overlays: `/` or `Ctrl+P` fuzzy quick-jump switcher; `Ctrl+F` global FTS5 search overlay with jump-to-message.
- **Verification**:
  - Automated TUI model tests covering draft save/restore, reply banner attach/cancel, `@` mention filtering, quick-jump selection, and `Ctrl+F` jump-to-message.

#### Step 12: Media Cache TTL, Inline Kitty/Sixel Previews, OS Notifications & NFR Hardening
- **Deliverables**:
  - Lazy on-demand media download (`o` / CLI) to `~/.cache/budgie/media/` with atomic writes and background TTL/size eviction.
  - Terminal capability detection for **Kitty Graphics Protocol** and **Sixel** inline previews, falling back cleanly to metadata chip + OS external open (`open` / `xdg-open`).
  - Optional daemon desktop notifications (`internal/notify`, respecting `is_muted`, burst-throttled, macOS + Linux).
  - Profiling & hardening pass: `pprof` idle RSS audit, cold CLI latency audit, `0600`/`0700` permission & log-redaction audit.
- **Verification**:
  - Protocol encoder tests for Kitty/Sixel + fallback; cache TTL eviction tests.
  - Automated verification gate:
    - `go test -race ./...` passes across all packages
    - Cold CLI command latency **<50ms**
    - FTS5 search (50k msgs) **<10ms**
    - Daemon idle RSS **<40 MB**

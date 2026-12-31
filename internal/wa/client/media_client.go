package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	waBinary "budgie/internal/wa/binary"
	"budgie/internal/wa/media"
	"budgie/internal/wa/types"
)

// MediaConn caches WhatsApp MMS upload/download host routing and auth token.
type MediaConn struct {
	Auth      string
	Hosts     []string
	ExpiresAt time.Time
}

// UploadResult holds the server URLs and crypto hashes produced by UploadMediaFile.
type UploadResult struct {
	URL           string
	DirectPath    string
	MediaKey      []byte
	FileSHA256    []byte
	FileEncSHA256 []byte
	FileLength    uint64
}

var (
	mediaConnMu    sync.Mutex
	mediaConnCache *MediaConn
)

// RefreshMediaConn queries WhatsApp for active MMS hosts & auth token (cached until TTL expiry).
func (c *Client) RefreshMediaConn(ctx context.Context, force bool) (*MediaConn, error) {
	mediaConnMu.Lock()
	if !force && mediaConnCache != nil && time.Now().Before(mediaConnCache.ExpiresAt) {
		mc := mediaConnCache
		mediaConnMu.Unlock()
		return mc, nil
	}
	mediaConnMu.Unlock()

	resp, err := c.sendIQ(ctx, waBinary.Node{
		Tag:     "iq",
		Attrs:   waBinary.Attrs{"type": "set", "xmlns": "w:m", "to": types.ServerJID},
		Content: []waBinary.Node{{Tag: "media_conn"}},
	})
	if err != nil {
		return nil, err
	}
	mcNode, ok := resp.ChildByTag("media_conn")
	if !ok {
		return nil, fmt.Errorf("media_conn response missing node")
	}
	ttl := mcNode.AttrInt("ttl")
	if ttl <= 0 {
		ttl = 300
	}
	var hosts []string
	for _, h := range mcNode.ChildrenByTag("host") {
		if hn := h.AttrString("hostname"); hn != "" {
			hosts = append(hosts, hn)
		}
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("media_conn returned no hosts")
	}
	mc := &MediaConn{
		Auth:      mcNode.AttrString("auth"),
		Hosts:     hosts,
		ExpiresAt: time.Now().Add(time.Duration(ttl-15) * time.Second),
	}
	mediaConnMu.Lock()
	mediaConnCache = mc
	mediaConnMu.Unlock()
	return mc, nil
}

// UploadMediaFile encrypts localPath via constant-memory streaming into a temp file and uploads it.
func (c *Client) UploadMediaFile(ctx context.Context, localPath string, mtype media.MediaType) (UploadResult, error) {
	mc, err := c.RefreshMediaConn(ctx, false)
	if err != nil {
		return UploadResult{}, err
	}
	return c.UploadMediaFileToBase(ctx, localPath, mtype, "https://"+mc.Hosts[0], mc.Auth)
}

// UploadMediaFileToBase streams encrypted upload to an explicit baseURL (used in production and tests).
func (c *Client) UploadMediaFileToBase(ctx context.Context, localPath string, mtype media.MediaType, baseURL, auth string) (UploadResult, error) {
	src, err := os.Open(localPath)
	if err != nil {
		return UploadResult{}, err
	}
	defer src.Close()

	tmp, err := os.CreateTemp("", "budgie-upload-*")
	if err != nil {
		return UploadResult{}, err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	encRes, err := media.EncryptStream(src, tmp, mtype)
	if err != nil {
		return UploadResult{}, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return UploadResult{}, err
	}

	token := base64.URLEncoding.EncodeToString(encRes.FileEncSHA256)
	q := url.Values{"auth": {auth}, "token": {token}}
	uploadURL := fmt.Sprintf("%s/mms/%s/%s?%s", baseURL, mtype.MMSType(), token, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, tmp)
	if err != nil {
		return UploadResult{}, err
	}
	req.ContentLength = int64(encRes.EncLength)
	req.Header.Set("Origin", "https://web.whatsapp.com")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("media upload failed: HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		URL        string `json:"url"`
		DirectPath string `json:"direct_path"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return UploadResult{}, fmt.Errorf("decode upload response: %w", err)
	}
	return UploadResult{
		URL:           parsed.URL,
		DirectPath:    parsed.DirectPath,
		MediaKey:      encRes.MediaKey,
		FileSHA256:    encRes.FileSHA256,
		FileEncSHA256: encRes.FileEncSHA256,
		FileLength:    encRes.PlainLength,
	}, nil
}

// DownloadMediaToFile downloads and streams decryption directly to an atomic file at destPath.
func (c *Client) DownloadMediaToFile(ctx context.Context, directPath string, mediaKey, fileSHA256, encSHA256 []byte, mtype media.MediaType, destPath string) error {
	mc, err := c.RefreshMediaConn(ctx, false)
	if err != nil {
		return err
	}
	dlURL := fmt.Sprintf("https://%s%s&hash=%s&mms-type=%s&__wa-mms=",
		mc.Hosts[0], directPath, base64.URLEncoding.EncodeToString(encSHA256), mtype.MMSType())
	return c.DownloadMediaURLToFile(ctx, dlURL, mediaKey, fileSHA256, encSHA256, mtype, destPath)
}

// DownloadMediaURLToFile downloads from an explicit URL and atomically decrypts to destPath.
func (c *Client) DownloadMediaURLToFile(ctx context.Context, dlURL string, mediaKey, fileSHA256, encSHA256 []byte, mtype media.MediaType, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("media download failed: HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".budgie-dl-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := media.DecryptStream(resp.Body, tmp, mediaKey, mtype, fileSHA256, encSHA256); err != nil {
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

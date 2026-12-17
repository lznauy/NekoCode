package feishu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"nekocode/internal/attachment"
	"nekocode/internal/cleanup"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type rejectImageRuntime struct {
	controlruntime.ConnectorRuntime
	path     string
	switched atomic.Bool
}

func (*rejectImageRuntime) CommandMenuIfCurrent(context.Context, string, string) (protocol.CommandMenu, bool) {
	return protocol.CommandMenu{}, false
}
func (s *rejectImageRuntime) CurrentSessionID() string {
	if s.switched.Load() {
		return "second"
	}
	return "first"
}
func (*rejectImageRuntime) ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	return "", controlruntime.LocalCommandNotCommand, nil
}
func (s *rejectImageRuntime) StartConnectorRun(_ context.Context, sessionID string, input controlruntime.Input) (controlruntime.RunID, error) {
	s.path = input.Images[0].Path
	if sessionID != s.CurrentSessionID() {
		return "", errors.New("session changed")
	}
	return "run", nil
}
func TestSessionSwitchDuringImageDownloadReleasesFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := Config{AppID: "image-test", AppSecret: "secret"}
	cfg.finishPairing("owner", "chat")
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	rt := &rejectImageRuntime{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "tenant_access_token"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"local-test-token","expire":7200}`))
		case strings.Contains(r.URL.Path, "/resources/"):
			rt.switched.Store(true)
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Disposition", `attachment; filename="image.png"`)
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"reply"}}`))
		}
	}))
	defer server.Close()
	client := newFeishuClient(cfg.AppID, cfg.AppSecret)
	client.api = lark.NewClient(cfg.AppID, cfg.AppSecret, lark.WithOpenBaseUrl(server.URL), lark.WithHttpClient(server.Client()))
	c := New(rt)
	c.api = client
	c.handleMessage(t.Context(), client, &larkim.P2MessageReceiveV1{Event: &larkim.P2MessageReceiveV1Data{
		Sender:  &larkim.EventSender{SenderId: &larkim.UserId{OpenId: strPtr("owner")}},
		Message: &larkim.EventMessage{MessageId: strPtr("msg"), ChatId: strPtr("chat"), MessageType: strPtr("image"), Content: strPtr(`{"image_key":"image"}`)},
	}})
	if rt.path == "" {
		t.Fatal("download did not reach runtime")
	}
	defer cleanup.Remove(rt.path)
	if _, err := os.Stat(rt.path); !os.IsNotExist(err) {
		t.Fatalf("rejected download retained: %v", err)
	}
}

func TestImageDownloadStopsBeforeSDKBuffersOversizedResource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/resources/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"test","expire":7200}`))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.(http.Flusher).Flush()
		block := make([]byte, 64<<10)
		for size := 0; size <= attachment.MaxImageBytes; size += len(block) {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	c := newFeishuClient("oversize-test", "secret")
	c.api = lark.NewClient(c.appID, c.appSecret, lark.WithOpenBaseUrl(server.URL), lark.WithHttpClient(resourceHTTPClient{server.Client()}))
	path := filepath.Join(t.TempDir(), "image.png")
	var limitErr *http.MaxBytesError
	if err := c.downloadImage(t.Context(), "message", "image", path); !errors.As(err, &limitErr) {
		t.Fatalf("SDK should stop at the attachment limit: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected download file: %v", err)
	}
}

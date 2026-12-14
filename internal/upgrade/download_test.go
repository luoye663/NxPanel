package upgrade

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luoye663/nxpanel/internal/app"
	"github.com/luoye663/nxpanel/internal/update"
)

func TestDownloadStreamProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewService(app.UpgradeConfig{})
		stream := s.hub.CreateSnapshotStream("upgrade:first")
		s.download = &downloadAttempt{Download: Download{AttemptID: "first", Version: "v1.0.0", Total: 3}, stream: stream}
		s.setDownloadStage(Downloading)
		sub := stream.SubscribeSnapshot()
		defer sub.Unsubscribe()
		if len(sub.History) != 1 || !strings.Contains(sub.History[0].Data, `"stage":"downloading"`) {
			t.Fatalf("initial: %v", sub.History)
		}
		reader := progressReader{source: strings.NewReader("abc"), service: s}
		read := func() {
			if _, err := reader.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
		}
		read()
		read()
		if len(sub.Events) != 1 || s.GetStatus().Download.Received != 2 {
			t.Fatal("throttle lost bytes or emitted extra events")
		}
		time.Sleep(250 * time.Millisecond)
		read()
		s.setDownloadStage(Validating)
		reconnect := stream.SubscribeSnapshot()
		defer reconnect.Unsubscribe()
		if len(reconnect.History) != 1 || !strings.Contains(reconnect.History[0].Data, `"stage":"validating"`) {
			t.Fatalf("replay: %v", reconnect.History)
		}
		s.download.publish(AwaitingRestart)
		for _, want := range []struct {
			stage    ProgressStage
			received int64
		}{{Downloading, 1}, {Downloading, 3}, {Validating, 3}, {AwaitingRestart, 3}} {
			var d Download
			if err := json.Unmarshal([]byte((<-sub.Events).Data), &d); err != nil || d.Stage != want.stage || d.Received != want.received || d.AttemptID != "first" {
				t.Fatalf("got %+v (%v), want %+v", d, err, want)
			}
		}
		if (<-sub.Events).Data != "[DONE]" || !stream.IsClosed() || stream.SubscriberCount() != 0 {
			t.Fatal("stream not finished")
		}
	})
}

func TestDownloadRetriesHaveIndependentStreams(t *testing.T) {
	s := NewService(app.UpgradeConfig{Enabled: true})
	s.candidate = &candidate{version: "v1.0.0"}
	s.Start(t.Context())
	defer s.Close()
	// 更新器不可达，预检失败也必须发送终态，且同版本重试不能复用旧流。
	client := update.NewClient(t.TempDir())
	attempt := func() string {
		if err := s.Prepare("v1.0.0", client); err != nil {
			t.Fatal(err)
		}
		id := s.GetStatus().Download.AttemptID
		sub := s.DownloadStream(id).SubscribeSnapshot()
		defer sub.Unsubscribe()
		events := sub.History
		timeout := time.After(2 * time.Second)
		for {
			select {
			case e, ok := <-sub.Events:
				if !ok {
					if len(events) < 2 || !strings.Contains(events[len(events)-2].Data, `"stage":"download_failed"`) || events[len(events)-1].Data != "[DONE]" || s.GetStatus().Download.Error == "" {
						t.Fatalf("failure: %v", events)
					}
					return id
				}
				events = append(events, e)
			case <-timeout:
				t.Fatal("no terminal event")
			}
		}
	}
	if attempt() == attempt() {
		t.Fatal("retry reused download stream")
	}
}

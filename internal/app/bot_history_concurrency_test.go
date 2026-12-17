package app

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"nekocode/provider/types"
)

func TestHistoryVisitorCanSwitchSession(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "first")
	b.sessions.ctxMgr.Add("user", "second")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.Add("user", "pending")
	var got []string
	switched := make(chan error, 1)
	err := b.WalkSessionHistory(t.Context(), id, func(msg types.Message) error {
		got = append(got, msg.Content)
		if len(got) > 1 {
			return nil
		}
		go func() {
			_, err := b.NewSession()
			switched <- err
		}()
		select {
		case err := <-switched:
			return err
		case <-time.After(3 * time.Second):
			return fmt.Errorf("history visitor blocked session switch")
		}
	})
	if err != nil || !slices.Equal(got, []string{"first", "second", "pending"}) || b.CurrentSessionID() == id {
		t.Fatalf("visited %q, session %q, err %v", got, b.CurrentSessionID(), err)
	}
}

func TestHistoryReadsStayWithinSessionDuringSwitch(t *testing.T) {
	b := newPersistTestBot(t)
	var ids []string
	for index, name := range []string{"session-A", "session-B"} {
		if _, err := b.NewSession(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 32-index*16; i++ {
			b.sessions.ctxMgr.Add("user", name)
		}
		if err := b.saveSession(); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, b.CurrentSessionID())
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	failures := make(chan error, 2)
	wg.Go(func() {
		<-start
		for i := 0; i < 300; i++ {
			if err := b.ResumeSession(ids[i%2]); err != nil {
				failures <- err
				return
			}
		}
	})
	wg.Go(func() {
		<-start
		for i := 0; i < 3000; i++ {
			page, err := b.HistoryPage(0, 32, 1<<20)
			if err != nil {
				failures <- err
				return
			}
			if len(page.Messages) != 32 && len(page.Messages) != 16 {
				failures <- fmt.Errorf("history length = %d", len(page.Messages))
				return
			}
			name := page.Messages[0].Content
			if (name == "session-A" && page.SessionID != ids[0]) || (name == "session-B" && page.SessionID != ids[1]) {
				failures <- fmt.Errorf("history for %s returned session ID %q", name, page.SessionID)
				return
			}
			for _, msg := range page.Messages {
				if msg.Content != name {
					failures <- fmt.Errorf("mixed history: %q and %q", name, msg.Content)
					return
				}
			}
			count := 0
			err = b.WalkSessionHistory(t.Context(), page.SessionID, func(msg types.Message) error {
				if msg.Content != name {
					return fmt.Errorf("mixed conversation: %q and %q", name, msg.Content)
				}
				count++
				return nil
			})
			if err == errSessionChanged && count == 0 {
				continue
			}
			if err != nil || count != len(page.Messages) {
				failures <- fmt.Errorf("walk returned %d of %d records: %v", count, len(page.Messages), err)
				return
			}
		}
	})
	close(start)
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}

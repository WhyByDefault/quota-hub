package admin

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"freetier2api-plugin/cpasdk/pluginabi"
	"freetier2api-plugin/internal/core"
	"freetier2api-plugin/internal/hostbridge"
)

func TestMemberCatalogTimeoutDuringHostCallback(t *testing.T) {
	svc, _ := newPortalFixture(t)
	member := core.Member{Status: core.MemberActive}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	hostbridge.Configure(func(_ string, method string, _ any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostAuthModels {
			t.Errorf("到期后不得继续查询目录，收到 %s", method)
			return nil, errors.New("unexpected callback")
		}
		close(entered)
		<-release
		return json.RawMessage(`{"credentials":[]}`), nil
	})
	t.Cleanup(func() { hostbridge.Configure(nil) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.portalMemberModels(ctx, member)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("目录未查询宿主")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("目录应返回取消状态，收到 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("目录查询等待了不可抢占的宿主回调")
	}
	once.Do(func() { close(release) })
	deadline := time.Now().Add(time.Second)
	for len(svc.memberCatalogSlots) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("目录查询未释放名额")
		}
		time.Sleep(time.Millisecond)
	}
}

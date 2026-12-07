package sse

import (
	"bytes"
	"testing"
	"time"
)

func TestDeliverLatestPreservesTerminalCompletedEventUnderFlood(t *testing.T) {
	// 模拟客户端极小缓冲区（仅 8）且暂未消费，连续灌入 200 条进度 + 1 条 completed 终态事件
	clientCh := make(chan []byte, 8)
	for i := 1; i <= 200; i++ {
		deliverLatest(clientCh, []byte(`event: task_progress`+"\n"+`data: {"status":"progress"}`+"\n\n"))
	}
	terminal := []byte(`event: task_progress` + "\n" + `data: {"taskId":"sub_1","status":"completed","current":450,"total":450}` + "\n\n")
	deliverLatest(clientCh, terminal)

	foundCompleted := false
	for {
		select {
		case msg := <-clientCh:
			if bytes.Contains(msg, []byte(`"status":"completed"`)) {
				foundCompleted = true
			}
		default:
			goto done
		}
	}
done:
	if !foundCompleted {
		t.Fatalf("expected terminal completed event to be preserved when client buffer overflows")
	}
}

func TestBrokerBroadcastProgressDoesNotBlockWithoutListener(t *testing.T) {
	broker := &SSEBroker{
		Notifier:       make(chan []byte, 4),
		newClients:     make(chan chan []byte),
		closingClients: make(chan chan []byte),
		clients:        make(map[chan []byte]bool),
	}

	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			broker.BroadcastProgress(ProgressPayload{
				TaskID:  "sub_flood",
				Status:  "progress",
				Current: i + 1,
				Total:   50,
			})
		}
		broker.BroadcastProgress(ProgressPayload{
			TaskID:  "sub_flood",
			Status:  "completed",
			Current: 50,
			Total:   50,
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("BroadcastProgress blocked under rapid burst")
	}

	foundCompleted := false
	for len(broker.Notifier) > 0 {
		msg := <-broker.Notifier
		if bytes.Contains(msg, []byte(`"status":"completed"`)) {
			foundCompleted = true
		}
	}
	if !foundCompleted {
		t.Fatalf("expected latest completed event preserved in Notifier queue")
	}
}

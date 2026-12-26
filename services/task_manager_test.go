package services

import (
	"context"
	"encoding/json"
	"strings"
	"sublink/models"
	"sublink/services/sse"
	"testing"
	"time"
)

func drainBrokerNotifier(broker *sse.SSEBroker) [][]byte {
	var drained [][]byte
	for {
		select {
		case raw := <-broker.Notifier:
			drained = append(drained, raw)
		default:
			return drained
		}
	}
}

func parseSSEProgressPayload(t *testing.T, raw []byte) sse.ProgressPayload {
	t.Helper()
	text := string(raw)
	idx := strings.Index(text, "data: ")
	if idx < 0 {
		t.Fatalf("SSE message missing data prefix: %q", text)
	}
	jsonPart := strings.TrimSpace(text[idx+len("data: "):])
	var payload sse.ProgressPayload
	if err := json.Unmarshal([]byte(jsonPart), &payload); err != nil {
		t.Fatalf("unmarshal SSE payload %q: %v", jsonPart, err)
	}
	return payload
}

func TestTaskManagerUpdateTotalResetsThrottleForPhaseTransition(t *testing.T) {
	broker := sse.GetSSEBroker()
	drainBrokerNotifier(broker)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Now()
	taskID := "speed_test_phase_transition"
	tm := &TaskManager{
		runningTasks: map[string]*RunningTask{
			taskID: {
				Task: &models.Task{
					ID:        taskID,
					Type:      models.TaskTypeSpeedTest,
					Name:      "phase-transition",
					Status:    models.TaskStatusRunning,
					Progress:  0,
					Total:     100,
					StartedAt: &now,
				},
				Context:   ctx,
				Cancel:    cancel,
				StartTime: now,
			},
		},
	}

	// 1. 最后一个测速节点完成（progress == total），立即广播并写入 LastBroadcastAt
	if err := tm.UpdateProgress(taskID, 100, "last-node", map[string]any{
		"status": "success",
		"phase":  "speed",
	}); err != nil {
		t.Fatalf("UpdateProgress(100/100): %v", err)
	}
	drainBrokerNotifier(broker)

	// 2. <1ms 后立即扩展 Total 并上报 purity_enrich (0/90)：UpdateTotal 必须重置节流，使 0/90 阶段切换事件绝不被 120ms 节流吞掉
	if err := tm.UpdateTotal(taskID, 190); err != nil {
		t.Fatalf("UpdateTotal(190): %v", err)
	}
	if err := tm.UpdateProgress(taskID, 100, "纯净度评估 (0/90) · 203.0.113.1", map[string]any{
		"status":        "progress",
		"phase":         "purity_enrich",
		"mode":          "tcp",
		"purityCurrent": 0,
		"purityTotal":   90,
	}); err != nil {
		t.Fatalf("UpdateProgress(purity_enrich 0/90): %v", err)
	}

	events := drainBrokerNotifier(broker)
	if len(events) != 2 {
		t.Fatalf("expected 2 SSE events (UpdateTotal + immediate 0/90 purity_enrich), got %d", len(events))
	}
	first := parseSSEProgressPayload(t, events[0])
	if first.Total != 190 || first.Current != 100 {
		t.Fatalf("unexpected UpdateTotal payload: %+v", first)
	}
	second := parseSSEProgressPayload(t, events[1])
	if second.Current != 100 || second.Total != 190 || second.CurrentItem != "纯净度评估 (0/90) · 203.0.113.1" {
		t.Fatalf("unexpected purity_enrich 0/90 payload: %+v", second)
	}
	resMap, ok := second.Result.(map[string]any)
	if !ok || resMap["phase"] != "purity_enrich" || resMap["purityCurrent"] != float64(0) || resMap["purityTotal"] != float64(90) {
		t.Fatalf("expected purity_enrich 0/90 metadata broadcast immediately, got %#v", second.Result)
	}
}

func TestTaskManagerTerminalStatusGuardsRejectLateProgressAndTotalUpdates(t *testing.T) {
	broker := sse.GetSSEBroker()

	for _, terminalStatus := range []models.TaskStatus{
		models.TaskStatusCancelled,
		models.TaskStatusCompleted,
		models.TaskStatusError,
	} {
		t.Run(string(terminalStatus), func(t *testing.T) {
			drainBrokerNotifier(broker)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			now := time.Now()
			taskID := "speed_test_terminal_" + string(terminalStatus)
			task := &models.Task{
				ID:          taskID,
				Type:        models.TaskTypeSpeedTest,
				Name:        "terminal-guard",
				Status:      terminalStatus,
				Progress:    50,
				Total:       100,
				CurrentItem: "frozen-item",
				StartedAt:   &now,
			}
			tm := &TaskManager{
				runningTasks: map[string]*RunningTask{
					taskID: {
						Task:      task,
						Context:   ctx,
						Cancel:    cancel,
						StartTime: now,
					},
				},
			}

			if err := tm.UpdateProgress(taskID, 99, "late-item", map[string]any{"phase": "purity_enrich"}); err == nil {
				t.Fatalf("UpdateProgress should fail for terminal status %q", terminalStatus)
			}
			if err := tm.UpdateTotal(taskID, 190); err == nil {
				t.Fatalf("UpdateTotal should fail for terminal status %q", terminalStatus)
			}
			if err := tm.CompleteTask(taskID, "late complete", nil); err == nil {
				t.Fatalf("CompleteTask should fail for terminal status %q", terminalStatus)
			}
			if err := tm.FailTask(taskID, "late fail"); err == nil {
				t.Fatalf("FailTask should fail for terminal status %q", terminalStatus)
			}

			if task.Status != terminalStatus || task.Progress != 50 || task.Total != 100 || task.CurrentItem != "frozen-item" {
				t.Fatalf("terminal task was mutated: %+v", task)
			}
			if events := drainBrokerNotifier(broker); len(events) != 0 {
				t.Fatalf("expected 0 SSE broadcasts for terminal status %q, got %d", terminalStatus, len(events))
			}
		})
	}
}

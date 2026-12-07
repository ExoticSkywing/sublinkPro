package sse

import (
	"encoding/json"
	"fmt"
	"sublink/utils"
	"sync"
	"time"
)

// SSEBroker manages Server-Sent Events clients and broadcasting
type SSEBroker struct {
	// Events are pushed to this channel by the main events-gathering routine
	Notifier chan []byte

	// New client connections
	newClients chan chan []byte

	// Closed client connections
	closingClients chan chan []byte

	// Client connections registry
	clients map[chan []byte]bool

	// Mutex to protect the clients map
	mutex sync.Mutex
}

var (
	sseBroker *SSEBroker
	sseOnce   sync.Once
)

// GetSSEBroker returns the singleton instance of the SSEBroker
func GetSSEBroker() *SSEBroker {
	sseOnce.Do(func() {
		sseBroker = &SSEBroker{
			Notifier:       make(chan []byte, 512), // 扩大广播缓冲，防止高频任务事件瞬时积压
			newClients:     make(chan chan []byte),
			closingClients: make(chan chan []byte),
			clients:        make(map[chan []byte]bool),
		}
	})
	return sseBroker
}

// Listen starts the broker to listen for incoming and closing clients
func (broker *SSEBroker) Listen() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case s := <-broker.newClients:
			// A new client has connected.
			// Register their message channel
			broker.mutex.Lock()
			broker.clients[s] = true
			broker.mutex.Unlock()
			utils.Info("Client added. %d registered clients", len(broker.clients))

		case s := <-broker.closingClients:
			// A client has detached and we want to stop sending them messages.
			broker.mutex.Lock()
			delete(broker.clients, s)
			broker.mutex.Unlock()
			utils.Info("Removed client. %d registered clients", len(broker.clients))

		case event := <-broker.Notifier:
			// 向所有已连接客户端投递事件；若某客户端队列已满，先丢弃最旧一条再写入最新事件（丢旧保新），
			// 确保 completed / error / cancelled 等终态通知绝不会被历史进度挤丢
			broker.mutex.Lock()
			for clientMessageChan := range broker.clients {
				deliverLatest(clientMessageChan, event)
			}
			broker.mutex.Unlock()

		case <-ticker.C:
			// Send heartbeat to all clients
			broker.mutex.Lock()
			heartbeatMsg := []byte("event: heartbeat\ndata: ping\n\n")
			for clientMessageChan := range broker.clients {
				select {
				case clientMessageChan <- heartbeatMsg:
				default:
					// Client buffer full, skip heartbeat (they're probably processing messages)
				}
			}
			broker.mutex.Unlock()
		}
	}
}

// AddClient adds a client to the broker
func (broker *SSEBroker) AddClient(clientChan chan []byte) {
	broker.newClients <- clientChan
}

// RemoveClient removes a client from the broker
func (broker *SSEBroker) RemoveClient(clientChan chan []byte) {
	broker.closingClients <- clientChan
}

// Broadcast sends a message to all clients
func (broker *SSEBroker) Broadcast(message string) {
	deliverLatest(broker.Notifier, []byte(message))
}

// BroadcastJSONEvent sends structured JSON data to all SSE clients.
func (broker *SSEBroker) BroadcastJSONEvent(event string, payload any) {
	jsonData, err := json.Marshal(payload)
	if err != nil {
		utils.Error("Error marshaling SSE payload: %v", err)
		return
	}
	msg := fmt.Sprintf("event: %s\ndata: %s\n\n", event, jsonData)
	deliverLatest(broker.Notifier, []byte(msg))
}

// ProgressPayload defines the payload for progress updates.
type ProgressPayload struct {
	TaskID      string `json:"taskId"`              // 任务唯一标识
	TaskType    string `json:"taskType"`            // 任务类型: speed_test, sub_update
	TaskName    string `json:"taskName"`            // 任务名称（如订阅名称）
	Status      string `json:"status"`              // started, progress, completed, error
	Current     int    `json:"current"`             // 当前进度
	Total       int    `json:"total"`               // 总数
	CurrentItem string `json:"currentItem"`         // 当前处理的项目名称
	Result      any    `json:"result"`              // 当前项目的结果
	Message     string `json:"message"`             // 可选的消息
	Time        string `json:"time"`                // 时间戳
	StartTime   int64  `json:"startTime,omitempty"` // 任务开始时间戳(毫秒)
}

// BroadcastProgress sends a progress update to all clients.
func (broker *SSEBroker) BroadcastProgress(payload ProgressPayload) {
	// Ensure time is set
	if payload.Time == "" {
		payload.Time = time.Now().Format("2006-01-02 15:04:05")
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		utils.Error("Error marshaling SSE progress payload: %v", err)
		return
	}
	msg := fmt.Sprintf("event: task_progress\ndata: %s\n\n", jsonData)
	deliverLatest(broker.Notifier, []byte(msg))
}

// deliverLatest 以“丢旧保新”策略向带缓冲通道写入消息，避免满队列阻塞发送方或丢失最新的终态事件
func deliverLatest(ch chan []byte, msg []byte) {
	select {
	case ch <- msg:
		return
	default:
	}
	// 队列已满时先淘汰最旧的一条消息，再尝试写入最新消息
	select {
	case <-ch:
	default:
	}
	select {
	case ch <- msg:
	default:
	}
}

package api

import (
	"io"
	"sublink/services/sse"

	"github.com/gin-gonic/gin"
)

// StreamSSE 处理服务端事件流连接。
func StreamSSE(c *gin.Context) {
	broker := sse.GetSSEBroker()

	clientChan := make(chan []byte, 256)
	broker.AddClient(clientChan)

	defer func() {
		broker.RemoveClient(clientChan)
		func() {
			defer func() {
				_ = recover()
			}()
			close(clientChan)
		}()
	}()

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("Transfer-Encoding", "chunked")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.Flush()

	c.Stream(func(w io.Writer) bool {
		select {
		case <-c.Request.Context().Done():
			return false
		case msg, ok := <-clientChan:
			if !ok {
				return false
			}
			if _, err := c.Writer.Write(msg); err != nil {
				return false
			}
			c.Writer.Flush()
			return true
		}
	})
}

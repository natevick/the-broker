package daemon

import (
	"net"
	"sync"
)

type paneClient struct {
	conn   net.Conn
	mu     sync.Mutex
	wake   *sync.Cond
	frames [][]byte
	ending bool
	closed bool
}

func newPaneClient(conn net.Conn) *paneClient {
	c := &paneClient{conn: conn}
	c.wake = sync.NewCond(&c.mu)
	return c
}

func (c *paneClient) push(frame []byte) {
	c.mu.Lock()
	if !c.closed && !c.ending {
		c.frames = append(c.frames, frame)
		c.wake.Signal()
	}
	c.mu.Unlock()
}

func (c *paneClient) close() {
	c.mu.Lock()
	c.closed = true
	c.frames = nil
	c.wake.Signal()
	c.mu.Unlock()
	_ = c.conn.Close()
}

func (c *paneClient) finish() {
	c.mu.Lock()
	c.ending = true
	c.wake.Signal()
	c.mu.Unlock()
}

func (c *paneClient) writeLoop() {
	for {
		c.mu.Lock()
		for len(c.frames) == 0 && !c.closed && !c.ending {
			c.wake.Wait()
		}
		if c.closed || len(c.frames) == 0 {
			c.mu.Unlock()
			c.close()
			return
		}
		batch := c.frames
		c.frames = nil
		c.mu.Unlock()
		for _, frame := range batch {
			if _, err := c.conn.Write(frame); err != nil {
				c.close()
				return
			}
		}
	}
}

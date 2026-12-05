package daemon

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// ClientInfo describes a connected thin client in agentd.
type ClientInfo struct {
	ID          string
	Conn        net.Conn
	ConnectedAt time.Time
	Subscribed  map[string]bool
}

// ClientRegistry tracks all active IPC client connections and their session subscriptions.
type ClientRegistry struct {
	mu      sync.RWMutex
	clients map[string]*ClientInfo
	seq     atomic.Uint64
}

// NewClientRegistry constructs an empty ClientRegistry.
func NewClientRegistry() *ClientRegistry {
	return &ClientRegistry{
		clients: make(map[string]*ClientInfo),
	}
}

// Register adds a newly connected client and returns its ClientInfo.
func (r *ClientRegistry) Register(conn net.Conn) *ClientInfo {
	id := fmt.Sprintf("client-%d", r.seq.Add(1))
	info := &ClientInfo{
		ID:          id,
		Conn:        conn,
		ConnectedAt: time.Now().UTC(),
		Subscribed:  make(map[string]bool),
	}
	r.mu.Lock()
	r.clients[id] = info
	r.mu.Unlock()
	return info
}

// Unregister removes a client on disconnect. Note that active sessions continue
// running uninterrupted in the daemon (detached lifecycle).
func (r *ClientRegistry) Unregister(clientID string) {
	r.mu.Lock()
	delete(r.clients, clientID)
	r.mu.Unlock()
}

// Subscribe records that clientID is subscribed to sessionID.
func (r *ClientRegistry) Subscribe(clientID, sessionID string) {
	r.mu.Lock()
	if c, ok := r.clients[clientID]; ok {
		c.Subscribed[sessionID] = true
	}
	r.mu.Unlock()
}

// SubscribersFor returns the IDs of all clients currently subscribed to sessionID.
func (r *ClientRegistry) SubscribersFor(sessionID string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var ids []string
	for id, c := range r.clients {
		if c.Subscribed[sessionID] {
			ids = append(ids, id)
		}
	}
	return ids
}

// Count returns the number of currently connected clients.
func (r *ClientRegistry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.clients)
}

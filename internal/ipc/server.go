package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/core"
	"github.com/Long-Honey-Road/Go-loom/model"
)

type chat struct {
	session *core.Session
	mu      sync.Mutex
	clients map[*client]struct{}
	history []Message
	active  []ServerMessage
	turns   sync.WaitGroup
}

type client struct {
	conn net.Conn
	out  chan ServerMessage
}

func Serve(ctx context.Context, listener *net.UnixListener, session *core.Session) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	room := chat{
		session: session,
		clients: make(map[*client]struct{}),
		history: historyMessages(session.History()),
	}
	var clients sync.WaitGroup
	defer func() {
		cancel()
		stop()
		listener.Close()
		clients.Wait()
		room.turns.Wait()
	}()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		clients.Go(func() { room.serveClient(ctx, conn) })
	}
}

func (r *chat) serveClient(ctx context.Context, conn net.Conn) {
	clientCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(clientCtx, func() { conn.Close() })
	c := &client{conn: conn, out: make(chan ServerMessage, 64)}

	r.mu.Lock()
	// Replay and registration share the lock so a live update cannot slip between them.
	initial := append([]ServerMessage{{Type: "history", Messages: r.history}}, r.active...)
	r.clients[c] = struct{}{}
	r.mu.Unlock()

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer conn.Close()
		enc := json.NewEncoder(conn)
		write := func(msg ServerMessage) error {
			if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return err
			}
			return enc.Encode(msg)
		}
		for _, msg := range initial {
			if write(msg) != nil {
				return
			}
		}
		for {
			select {
			case <-clientCtx.Done():
				return
			case msg := <-c.out:
				if write(msg) != nil {
					return
				}
			}
		}
	}()
	defer func() {
		r.mu.Lock()
		delete(r.clients, c)
		r.mu.Unlock()
		cancel()
		stop()
		conn.Close()
		<-writerDone
	}()

	input := bufio.NewScanner(conn)
	for input.Scan() {
		var request ClientMessage
		err := json.Unmarshal(input.Bytes(), &request)
		if err != nil || request.Type != "prompt" || strings.TrimSpace(request.Text) == "" {
			c.send(ServerMessage{Type: "rejected", Text: "expected a prompt with non-empty text"})
			continue
		}
		r.startTurn(ctx, c, request.Text)
	}
}

func (r *chat) startTurn(ctx context.Context, c *client, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if len(r.active) != 0 {
		c.send(ServerMessage{Type: "rejected", Text: "a turn is already running"})
		return
	}
	start := ServerMessage{Type: "turn_started", Text: text}
	r.active = append(r.active, start)
	r.broadcast(start)

	r.turns.Go(func() {
		answer, err := r.session.Run(ctx, text, func(e core.Event) {
			msg := ServerMessage{Type: string(e.Kind), Text: e.Text, ToolCall: e.ToolCall, Tool: e.Tool}
			r.mu.Lock()
			r.active = append(r.active, msg)
			r.broadcast(msg)
			r.mu.Unlock()
		})
		r.mu.Lock()
		defer r.mu.Unlock()
		r.active = nil
		if err != nil {
			r.broadcast(ServerMessage{Type: "error", Text: err.Error()})
			return
		}
		r.history = historyMessages(r.session.History())
		r.broadcast(ServerMessage{Type: "done", Text: answer})
	})
}

func (r *chat) broadcast(msg ServerMessage) {
	for c := range r.clients {
		c.send(msg)
	}
}

func (c *client) send(msg ServerMessage) {
	select {
	case c.out <- msg:
	default:
		// A UI that stops reading must not stall the model or other clients.
		c.conn.Close()
	}
}

func historyMessages(history []model.Message) []Message {
	messages := make([]Message, len(history))
	for i, m := range history {
		messages[i] = Message{Role: m.Role, Content: m.Content}
	}
	return messages
}

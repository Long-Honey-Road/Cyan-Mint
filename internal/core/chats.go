package core

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Long-Honey-Road/Go-loom/agent"
)

type ChatID string
type TurnID uint64

var (
	ErrChatNotFound = errors.New("chat not found")
	ErrQueueFull    = errors.New("the message queue is full")
	ErrEmptyPrompt  = errors.New("expected non-empty text")
)

const (
	MessageQueued EventKind = "message_queued"
	TurnStarted   EventKind = "turn_started"
	TurnDone      EventKind = "done"
	TurnError     EventKind = "error"
)

const (
	defaultChatTitle  = "New chat"
	MaxQueuedMessages = 32
	ResponseFailed    = "response_failed"
)

type ChatInfo struct {
	ID    ChatID
	Title string
}

type UserMessage struct {
	ID         uint64 // Insertion order within the turn, starting at one.
	Text       string
	AcceptedAt time.Time
}
type TurnMessages struct {
	ID       TurnID
	Messages []UserMessage
}
type CompletedTurn struct {
	TurnMessages
	Answer  string
	Failure string
}
type Admission struct {
	TurnID    TurnID
	MessageID uint64
	Queued    bool
}

type HistoryPage struct {
	Turns  []CompletedTurn
	Before TurnID
}

type ChatEvent struct {
	ChatID   ChatID
	TurnID   TurnID
	Messages []UserMessage
	Code     string
	Event
}

type ChatSnapshot struct {
	History HistoryPage
	Queued  *TurnMessages
	Replay  []ChatEvent
}

type Subscription struct {
	events chan ChatEvent
	done   chan struct{}
	close  func()
}

func (s *Subscription) Events() <-chan ChatEvent { return s.events }
func (s *Subscription) Done() <-chan struct{}    { return s.done }
func (s *Subscription) Close()                   { s.close() }

type Chats struct {
	mu             sync.Mutex
	byID           map[ChatID]*chat
	order          []ChatID
	defaultID      ChatID
	active         *runningTurn
	readyToResume  []resumingTurn
	queue          []ChatID
	queuedMessages int
	turns          sync.WaitGroup
	agent          *agent.Agent
	system         string
}

type chat struct {
	info        ChatInfo
	history     []CompletedTurn
	nextTurnID  TurnID
	pending     *queuedTurn
	running     *runningTurn
	subscribers map[*Subscription]struct{}
}

type queuedTurn struct {
	TurnMessages
	ctx context.Context
}

type runningTurn struct {
	chatID ChatID
	id     TurnID
	replay []ChatEvent
}

type resumingTurn struct {
	run     *runningTurn
	ctx     context.Context
	granted chan struct{}
}

func NewChats(a *agent.Agent, system string) *Chats {
	chats := &Chats{byID: make(map[ChatID]*chat), agent: a, system: system}
	chats.defaultID = chats.Create("General").ID
	return chats
}

func (c *Chats) DefaultID() ChatID { return c.defaultID }

func (c *Chats) Create(title string) ChatInfo {
	title = strings.TrimSpace(title)
	if title == "" {
		title = defaultChatTitle
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.createLocked(title).info
}

func (c *Chats) createLocked(title string) *chat {
	ch := &chat{
		info:        ChatInfo{ID: ChatID(rand.Text()), Title: title},
		subscribers: make(map[*Subscription]struct{}),
	}
	c.byID[ch.info.ID] = ch
	c.order = append(c.order, ch.info.ID)
	return ch
}

func (c *Chats) List() []ChatInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	chats := make([]ChatInfo, 0, len(c.order))
	for _, id := range c.order {
		chats = append(chats, c.byID[id].info)
	}
	return chats
}

func (c *Chats) History(id ChatID, before TurnID, limit int) (HistoryPage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.byID[id]
	if ch == nil {
		return HistoryPage{}, ErrChatNotFound
	}
	return historyPage(ch.history, before, limit), nil
}

func historyPage(history []CompletedTurn, before TurnID, limit int) HistoryPage {
	if limit <= 0 {
		limit = 20
	}
	end := len(history)
	if before != 0 {
		end = sort.Search(len(history), func(i int) bool { return history[i].ID >= before })
	}
	start := max(0, end-min(limit, 100))
	page := HistoryPage{Turns: slices.Clone(history[start:end])}
	for i := range page.Turns {
		page.Turns[i].Messages = slices.Clone(page.Turns[i].Messages)
	}
	if start > 0 {
		page.Before = history[start].ID
	}
	return page
}

func (c *Chats) Open(id ChatID) (ChatSnapshot, *Subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.byID[id]
	if ch == nil {
		return ChatSnapshot{}, nil, ErrChatNotFound
	}
	snapshot := ChatSnapshot{History: historyPage(ch.history, 0, 0)}
	if ch.pending != nil {
		snapshot.Queued = &TurnMessages{ID: ch.pending.ID, Messages: slices.Clone(ch.pending.Messages)}
	}
	if ch.running != nil {
		snapshot.Replay = slices.Clone(ch.running.replay)
	}
	return snapshot, c.subscribeLocked(ch), nil
}

func (c *Chats) subscribeLocked(ch *chat) *Subscription {
	sub := &Subscription{events: make(chan ChatEvent, 64), done: make(chan struct{})}
	sub.close = func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		ch.unsubscribe(sub)
	}
	ch.subscribers[sub] = struct{}{}
	return sub
}

func (ch *chat) unsubscribe(sub *Subscription) {
	if _, attached := ch.subscribers[sub]; attached {
		delete(ch.subscribers, sub)
		close(sub.done)
	}
}

func (ch *chat) broadcast(event ChatEvent) {
	for sub := range ch.subscribers {
		select {
		case sub.events <- event:
		default:
			ch.unsubscribe(sub)
		}
	}
}

// StartChat creates and subscribes to a new chat while accepting its first message.
func (c *Chats) StartChat(ctx context.Context, title, text string) (ChatInfo, Admission, *Subscription, error) {
	if strings.TrimSpace(text) == "" {
		return ChatInfo{}, Admission{}, nil, ErrEmptyPrompt
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return ChatInfo{}, Admission{}, nil, err
	}
	if c.queuedMessages >= MaxQueuedMessages {
		return ChatInfo{}, Admission{}, nil, ErrQueueFull
	}

	title = strings.TrimSpace(title)
	if title == "" {
		usedTitles := make(map[string]bool, len(c.byID))
		for _, ch := range c.byID {
			usedTitles[ch.info.Title] = true
		}
		title = defaultChatTitle
		for suffix := 2; usedTitles[title]; suffix++ {
			title = defaultChatTitle + " " + strconv.Itoa(suffix)
		}
	}
	ch := c.createLocked(title)
	sub := c.subscribeLocked(ch)
	return ch.info, c.enqueueLocked(ctx, ch, text), sub, nil
}

func (c *Chats) SubmitTurn(ctx context.Context, id ChatID, text string) (Admission, error) {
	if strings.TrimSpace(text) == "" {
		return Admission{}, ErrEmptyPrompt
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Admission{}, err
	}
	ch := c.byID[id]
	if ch == nil {
		return Admission{}, ErrChatNotFound
	}
	if c.queuedMessages >= MaxQueuedMessages {
		return Admission{}, ErrQueueFull
	}
	return c.enqueueLocked(ctx, ch, text), nil
}

func (c *Chats) enqueueLocked(ctx context.Context, ch *chat, text string) Admission {
	if ch.pending == nil {
		ch.nextTurnID++
		ch.pending = &queuedTurn{ctx: ctx, TurnMessages: TurnMessages{ID: ch.nextTurnID}}
		c.queue = append(c.queue, ch.info.ID)
	}
	pending := ch.pending
	message := UserMessage{ID: uint64(len(pending.Messages) + 1), Text: text, AcceptedAt: time.Now().UTC()}
	pending.Messages = append(pending.Messages, message)
	c.queuedMessages++
	c.startNextLocked()
	admission := Admission{TurnID: pending.ID, MessageID: message.ID, Queued: ch.pending == pending}
	if admission.Queued {
		ch.broadcast(ChatEvent{
			ChatID: ch.info.ID, TurnID: pending.ID, Messages: []UserMessage{message},
			Event: Event{Kind: MessageQueued},
		})
	}
	return admission
}

func (c *Chats) startNextLocked() {
	if c.active != nil {
		return
	}
	for len(c.readyToResume) > 0 {
		next := c.readyToResume[0]
		c.readyToResume = slices.Delete(c.readyToResume, 0, 1)
		if next.ctx.Err() == nil {
			c.active = next.run
			close(next.granted)
			return
		}
	}
	index := slices.IndexFunc(c.queue, func(id ChatID) bool { return c.byID[id].running == nil })
	if index < 0 {
		return
	}
	ch := c.byID[c.queue[index]]
	c.queue = slices.Delete(c.queue, index, index+1)
	pending := ch.pending
	ch.pending = nil
	c.queuedMessages -= len(pending.Messages)
	run := &runningTurn{chatID: ch.info.ID, id: pending.ID}
	c.active, ch.running = run, run
	start := run.event(Event{Kind: TurnStarted})
	start.Messages = pending.Messages
	run.replay = append(run.replay, start)
	ch.broadcast(start)
	history := slices.Clone(ch.history)
	c.turns.Go(func() { c.execute(pending.ctx, ch, run, history, pending.TurnMessages) })
}

func (c *Chats) yield(ctx context.Context, run *runningTurn, wait func(context.Context) error) error {
	c.mu.Lock()
	if c.active != run {
		c.mu.Unlock()
		return errors.New("turn cannot yield without the execution slot")
	}
	c.active = nil
	c.startNextLocked()
	c.mu.Unlock()

	waitErr := wait(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	next := resumingTurn{run: run, ctx: ctx, granted: make(chan struct{})}
	c.mu.Lock()
	c.readyToResume = append(c.readyToResume, next)
	c.startNextLocked()
	c.mu.Unlock()
	select {
	case <-next.granted:
		return waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *runningTurn) event(event Event) ChatEvent {
	return ChatEvent{ChatID: r.chatID, TurnID: r.id, Event: event}
}

func (c *Chats) execute(ctx context.Context, ch *chat, run *runningTurn, history []CompletedTurn, input TurnMessages) {
	result := CompletedTurn{TurnMessages: input}
	err := ctx.Err()
	if err == nil {
		yield := func(ctx context.Context, wait func(context.Context) error) error { return c.yield(ctx, run, wait) }
		result.Answer, err = runTurn(ctx, c.agent, c.system, history, input.Messages, run, yield, func(e Event) {
			event := run.event(e)
			c.mu.Lock()
			defer c.mu.Unlock()
			run.replay = append(run.replay, event)
			ch.broadcast(event)
		})
	}
	terminal := run.event(Event{Kind: TurnDone, Text: result.Answer})
	if err != nil {
		slog.Error("model turn failed", "chat_id", run.chatID, "turn_id", run.id, "error", err)
		result.Answer = ""
		result.Failure = ResponseFailed
		terminal = run.event(Event{Kind: TurnError})
		terminal.Code = result.Failure
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == run {
		c.active = nil
	}
	ch.running = nil
	ch.history = append(ch.history, result)
	ch.broadcast(terminal)
	c.startNextLocked()
}

// Wait waits for turns to finish after callers have stopped starting new turns.
func (c *Chats) Wait() { c.turns.Wait() }

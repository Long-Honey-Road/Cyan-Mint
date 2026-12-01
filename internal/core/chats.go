package core

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Long-Honey-Road/Go-loom/agent"
)

type ChatID string
type TurnID uint64

var (
	ErrChatNotFound = errors.New("chat not found")
	ErrBusy         = errors.New("a turn is already running")
	ErrEmptyPrompt  = errors.New("expected non-empty text")
)

const (
	TurnStarted EventKind = "turn_started"
	TurnDone    EventKind = "done"
	TurnError   EventKind = "error"
)

const defaultChatTitle = "New chat"

type ChatInfo struct {
	ID    ChatID
	Title string
}

type CompletedTurn struct {
	ID     TurnID
	Prompt string
	Answer string
}

type HistoryPage struct {
	Turns  []CompletedTurn
	Before TurnID
}

type ChatEvent struct {
	ChatID ChatID
	TurnID TurnID
	Event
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
	mu        sync.Mutex
	byID      map[ChatID]*chat
	order     []ChatID
	defaultID ChatID
	active    *runningTurn
	turns     sync.WaitGroup
	agent     *agent.Agent
	system    string
}

type chat struct {
	info        ChatInfo
	history     []CompletedTurn
	nextTurnID  TurnID
	subscribers map[*Subscription]struct{}
}

type runningTurn struct {
	chatID ChatID
	id     TurnID
	replay []ChatEvent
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
	if start > 0 {
		page.Before = history[start].ID
	}
	return page
}

func (c *Chats) Open(id ChatID) (HistoryPage, []ChatEvent, *Subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.byID[id]
	if ch == nil {
		return HistoryPage{}, nil, nil, ErrChatNotFound
	}
	page := historyPage(ch.history, 0, 0)
	var replay []ChatEvent
	if c.active != nil && c.active.chatID == id {
		replay = slices.Clone(c.active.replay)
	}
	return page, replay, c.subscribeLocked(ch), nil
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

// StartChat creates and subscribes to a new chat while reserving the first turn.
func (c *Chats) StartChat(ctx context.Context, title, text string) (ChatInfo, TurnID, *Subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(text) == "" {
		return ChatInfo{}, 0, nil, ErrEmptyPrompt
	}
	if err := ctx.Err(); err != nil {
		return ChatInfo{}, 0, nil, err
	}
	if c.active != nil {
		return ChatInfo{}, 0, nil, ErrBusy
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
	return ch.info, c.startTurnLocked(ctx, ch, text), sub, nil
}

func (c *Chats) StartTurn(ctx context.Context, id ChatID, text string) (TurnID, error) {
	if strings.TrimSpace(text) == "" {
		return 0, ErrEmptyPrompt
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	ch := c.byID[id]
	if ch == nil {
		return 0, ErrChatNotFound
	}
	if c.active != nil {
		return 0, ErrBusy
	}
	return c.startTurnLocked(ctx, ch, text), nil
}

func (c *Chats) startTurnLocked(ctx context.Context, ch *chat, text string) TurnID {
	ch.nextTurnID++
	run := &runningTurn{chatID: ch.info.ID, id: ch.nextTurnID}
	c.active = run
	start := run.event(Event{Kind: TurnStarted, Text: text})
	run.replay = append(run.replay, start)
	ch.broadcast(start)
	history := slices.Clone(ch.history)
	c.turns.Go(func() { c.execute(ctx, ch, run, history, text) })
	return run.id
}

func (r *runningTurn) event(event Event) ChatEvent {
	return ChatEvent{ChatID: r.chatID, TurnID: r.id, Event: event}
}

func (c *Chats) execute(ctx context.Context, ch *chat, run *runningTurn, history []CompletedTurn, text string) {
	answer, err := runTurn(ctx, c.agent, c.system, history, text, func(e Event) {
		event := run.event(e)
		c.mu.Lock()
		defer c.mu.Unlock()
		run.replay = append(run.replay, event)
		ch.broadcast(event)
	})

	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = nil
	if err != nil {
		ch.broadcast(run.event(Event{Kind: TurnError, Text: err.Error()}))
		return
	}
	ch.history = append(ch.history, CompletedTurn{ID: run.id, Prompt: text, Answer: answer})
	ch.broadcast(run.event(Event{Kind: TurnDone, Text: answer}))
}

// Wait waits for turns to finish after callers have stopped starting new turns.
func (c *Chats) Wait() { c.turns.Wait() }

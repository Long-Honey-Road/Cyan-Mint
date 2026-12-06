package codemode

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
)

const (
	maxFrame          = 512 << 10
	MaxCode           = 32 << 10
	MaxToolReply      = 96 << 10
	MaxResult         = 64 << 10
	MaxLog            = 8 << 10
	MaxDiagnostic     = 1024
	MaxPartial        = 16 << 10
	maxPartialUpdates = 32
)

var (
	ErrProtocol      = errors.New("invalid Code Mode worker protocol")
	ErrWorkerStart   = errors.New("could not start Code Mode worker")
	ErrWorkerLost    = errors.New("Code Mode worker exited before sending a result")
	ErrWorkerTimeout = errors.New("Code Mode worker timed out")
)

type frame struct {
	Start    *startFrame  `json:"start,omitempty"`
	Call     *callFrame   `json:"call,omitempty"`
	Reply    *replyFrame  `json:"reply,omitempty"`
	Finished *finishFrame `json:"finished,omitempty"`
}

type startFrame struct {
	Request RunRequest `json:"request"`
	Permit  string     `json:"permit"`
}

type callFrame struct {
	Seq     uint32          `json:"seq"`
	Alias   string          `json:"alias,omitempty"`
	Args    json.RawMessage `json:"args,omitempty"`
	Partial json.RawMessage `json:"partial,omitempty"`
	Permit  string          `json:"permit"`
}

type replyFrame struct {
	Seq       uint32 `json:"seq"`
	Permit    string `json:"permit"`
	ToolLimit bool   `json:"tool_limit,omitempty"`
	ToolReply
}

type finishFrame struct {
	Permit string `json:"permit"`
	RunResult
}

func readFrame(r io.Reader) (frame, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return frame{}, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > maxFrame {
		return frame{}, fmt.Errorf("%w: frame size", ErrProtocol)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return frame{}, err
	}
	if !jsontext.Value(body).IsValid() {
		return frame{}, fmt.Errorf("%w: malformed JSON", ErrProtocol)
	}
	var message frame
	if err := json.Unmarshal(body, &message); err != nil {
		return frame{}, fmt.Errorf("%w: malformed message", ErrProtocol)
	}
	fields := 0
	for _, present := range []bool{message.Start != nil, message.Call != nil, message.Reply != nil, message.Finished != nil} {
		if present {
			fields++
		}
	}
	if fields != 1 {
		return frame{}, fmt.Errorf("%w: expected exactly one message", ErrProtocol)
	}
	return message, nil
}

func writeFrame(w io.Writer, message frame) error {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(message); err != nil {
		return err
	}
	body := bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})
	if len(body) > maxFrame {
		return fmt.Errorf("%w: frame size", ErrProtocol)
	}
	packet := make([]byte, 4, len(body)+4)
	binary.BigEndian.PutUint32(packet, uint32(len(body)))
	n, err := w.Write(append(packet, body...))
	if err == nil && n != len(body)+4 {
		return io.ErrShortWrite
	}
	return err
}

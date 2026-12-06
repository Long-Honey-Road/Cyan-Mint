package tools

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

const CodeRunRecord = "code_run"

type Record struct {
	Kind         string    `json:"kind,omitempty"`
	CallID       string    `json:"call_id"`
	ParentCallID string    `json:"parent_call_id,omitempty"`
	Tool         ToolID    `json:"tool"`
	Caller       Caller    `json:"caller"`
	At           time.Time `json:"at"`
	Status       Status    `json:"status"`
	Code         string    `json:"code,omitempty"`
	Cause        string    `json:"cause,omitempty"`
	Rule         string    `json:"rule,omitempty"`
}

type Journal struct {
	mu   sync.Mutex
	file *os.File
	err  error
}

func OpenJournal(path string) (*Journal, error) {
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("audit journal must be a private regular file")
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// Recovery must never run while a different daemon can still append.
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("lock audit journal: %w", err), file.Close())
	}
	j := &Journal{file: file}
	if err := j.recoverAttempts(); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("recover audit journal: %w", err)
	}
	dir, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = errors.Join(dir.Sync(), dir.Close())
	}
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("sync audit directory: %w", err)
	}
	return j, nil
}

func (j *Journal) Append(record Record) error {
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.err != nil {
		return j.err
	}
	if _, err := j.file.Write(append(line, '\n')); err != nil {
		j.err = err
	} else {
		j.err = j.file.Sync()
	}
	return j.err
}

func (j *Journal) recoverAttempts() error {
	reader := bufio.NewReaderSize(j.file, 16<<10)
	pending := make(map[string]Record)
	var offset int64
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			// A crash can leave an incomplete final record.
			if len(line) > 0 {
				if err := j.file.Truncate(offset); err != nil {
					return err
				}
			}
			break
		}
		if err != nil {
			return err
		}
		offset += int64(len(line))
		var record Record
		if err := json.Unmarshal(line, &record); err != nil {
			return err
		}
		if record.CallID == "" || record.Status == "" {
			return errors.New("audit record is missing its ID or status")
		}
		if record.Status == Started || record.Status == AwaitingApproval || record.Status == ApprovalGranted {
			pending[record.CallID] = record
		} else {
			delete(pending, record.CallID)
		}
	}
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		record := pending[id]
		if record.Kind == CodeRunRecord {
			record.Status, record.Code = Interrupted, "daemon_restarted"
		} else if record.Status == AwaitingApproval || record.Status == ApprovalGranted {
			record.Status, record.Code = Interrupted, "approval_interrupted"
		} else {
			record.Status, record.Code = Unknown, "interrupted"
		}
		record.At = time.Now().UTC()
		if err := j.Append(record); err != nil {
			return err
		}
	}
	return nil
}

func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.file.Close()
}

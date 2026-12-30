package api

import (
	"slices"
	"strings"
	"sync"
)

const (
	replyStoppedNote     = "Stopped by user"
	replyInterruptedNote = "Interrupted by an error"
)

type runReply struct {
	mu       sync.Mutex
	segments []string
	live     strings.Builder
	closed   bool
	stopped  bool
	save     sync.Once
	persist  func(content string)
}

func (r *runReply) stream(delta string) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.live.WriteString(delta)
	return true
}

func (r *runReply) discard() bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.live.Reset()
	return true
}

func (r *runReply) endStep(recorded string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	segment := r.live.String()
	if segment == "" {
		segment = recorded
	}
	r.live.Reset()
	if strings.TrimSpace(segment) != "" {
		r.segments = append(r.segments, segment)
	}
}

func (r *runReply) claim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.closed = true
	return true
}

func (r *runReply) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	r.stopped = true
}

func (r *runReply) marked(note string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	parts := slices.Clone(r.segments)
	if live := r.live.String(); strings.TrimSpace(live) != "" {
		parts = append(parts, live)
	}
	text := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if text == "" {
		return ""
	}
	if strings.Count(text, "```")%2 == 1 {
		text += "\n```"
	}
	return text + "\n\n_[" + note + "]_"
}

func (r *runReply) saveStopped() string {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if !stopped {
		return ""
	}
	content := r.marked(replyStoppedNote)
	r.save.Do(func() {
		if content != "" && r.persist != nil {
			r.persist(content)
		}
	})
	return content
}

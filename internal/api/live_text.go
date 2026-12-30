package api

type liveText struct {
	emit    func(AGUIEvent)
	base    AGUIEvent
	started bool
	reply   *runReply
}

func (l *liveText) send(eventType string, set func(*AGUIEvent)) {
	ev := l.base
	ev.Type = eventType
	if set != nil {
		set(&ev)
	}
	l.emit(ev)
}

func (l *liveText) delta(delta string) {
	if delta == "" || !l.reply.stream(delta) {
		return
	}
	if !l.started {
		l.started = true
		l.send(AGUIEventTextMessageStart, func(ev *AGUIEvent) { ev.Role = "assistant" })
	}
	l.send(AGUIEventTextMessageContent, func(ev *AGUIEvent) { ev.Delta = delta })
}

func (l *liveText) reset() {
	if !l.started || !l.reply.discard() {
		return
	}
	l.started = false
	l.send(AGUIEventTextMessageReset, nil)
}

func (l *liveText) end() {
	if l.started {
		l.send(AGUIEventTextMessageEnd, nil)
	}
}

func retryAware[T any](onRetry func(), call func() (T, error)) func() (T, error) {
	attempts := 0
	return func() (T, error) {
		if attempts > 0 && onRetry != nil {
			onRetry()
		}
		attempts++
		return call()
	}
}

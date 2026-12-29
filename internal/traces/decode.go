package traces

import (
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

type Span struct {
	SpanID       string
	TraceID      string
	ParentSpanID string
	Name         string
	Kind         string
	Status       string
	StartedAt    time.Time
	DurationMs   int64
	Attributes   []byte
	Fields
}

func Decode(body []byte, asJSON bool) (ptrace.Traces, error) {
	if asJSON {
		return (&ptrace.JSONUnmarshaler{}).UnmarshalTraces(body)
	}
	return (&ptrace.ProtoUnmarshaler{}).UnmarshalTraces(body)
}

func Convert(batch ptrace.Traces, machine string) (spans []Span, rejected int) {
	for _, group := range batch.ResourceSpans().All() {
		resource := plain(group.Resource().Attributes())
		for _, scoped := range group.ScopeSpans().All() {
			for _, raw := range scoped.Spans().All() {
				if raw.TraceID().IsEmpty() || raw.SpanID().IsEmpty() || raw.StartTimestamp() == 0 {
					rejected++
					continue
				}
				span, err := convert(raw, resource, scoped.Scope(), machine)
				if err != nil {
					rejected++
					continue
				}
				spans = append(spans, span)
			}
		}
	}
	return spans, rejected
}

func convert(raw ptrace.Span, resource map[string]any, scope pcommon.InstrumentationScope, machine string) (Span, error) {
	attrs := plain(raw.Attributes())
	fields := Normalise(resource, attrs)
	if machine != "" {
		fields.Machine = machine
	}
	status := "ok"
	if raw.Status().Code() == ptrace.StatusCodeError || (raw.Status().Code() == ptrace.StatusCodeUnset && fields.Failed) {
		status = "error"
	}
	fields.Internal = status == "ok" && internalStep(raw.Name(), attrs, fields)
	source := map[string]any{"resource": resource, "scope": clean(scope.Name())}
	if message := clean(raw.Status().Message()); message != "" {
		source["status_message"] = message
	}
	if events := raw.Events(); events.Len() > 0 {
		list := make([]any, 0, events.Len())
		for _, event := range events.All() {
			list = append(list, map[string]any{
				"name": clean(event.Name()), "time": event.Timestamp().AsTime(), "attributes": plain(event.Attributes()),
			})
		}
		source["events"] = list
	}
	if links := raw.Links(); links.Len() > 0 {
		list := make([]any, 0, links.Len())
		for _, link := range links.All() {
			list = append(list, map[string]any{
				"trace_id": link.TraceID().String(), "span_id": link.SpanID().String(), "attributes": plain(link.Attributes()),
			})
		}
		source["links"] = list
	}
	attrs["otlp"] = source
	encoded, err := json.Marshal(attrs)
	if err != nil {
		return Span{}, err
	}
	start := raw.StartTimestamp().AsTime()
	duration := raw.EndTimestamp().AsTime().Sub(start)
	if raw.EndTimestamp() < raw.StartTimestamp() {
		duration = 0
	}
	return Span{
		SpanID:       raw.SpanID().String(),
		TraceID:      raw.TraceID().String(),
		ParentSpanID: raw.ParentSpanID().String(),
		Name:         clean(raw.Name()),
		Kind:         strings.ToLower(raw.Kind().String()),
		Status:       status,
		StartedAt:    start,
		DurationMs:   duration.Round(time.Millisecond).Milliseconds(),
		Attributes:   encoded,
		Fields:       fields,
	}, nil
}

func plain(values pcommon.Map) map[string]any {
	out := make(map[string]any, values.Len())
	for key, value := range values.All() {
		out[clean(key)] = tidy(value.AsRaw())
	}
	return out
}

func tidy(value any) any {
	switch v := value.(type) {
	case string:
		return clean(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
	case []any:
		for i := range v {
			v[i] = tidy(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[clean(key)] = tidy(item)
		}
		return out
	}
	return value
}

func clean(value string) string {
	value = strings.ReplaceAll(value, "\x00", "")
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "\uFFFD")
	}
	return value
}

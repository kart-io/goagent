package observability

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// utf8Exporter 在导出前替换 span 中的非法 UTF-8（如按字节截断的错误文本）。
// OTLP 的 protobuf 编码遇到它会让整批失败，连带丢掉同批的正常 span。
type utf8Exporter struct {
	sdktrace.SpanExporter
}

func (e utf8Exporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	copied := false
	for i, span := range spans {
		if validSpan(span) {
			continue
		}
		if !copied {
			spans, copied = slices.Clone(spans), true
		}
		spans[i] = utf8Span{span}
	}
	return e.SpanExporter.ExportSpans(ctx, spans)
}

// utf8Span 只改写含文本的字段，其余沿用原 span。
type utf8Span struct {
	sdktrace.ReadOnlySpan
}

func (s utf8Span) Name() string { return cleanUTF8(s.ReadOnlySpan.Name()) }

func (s utf8Span) Status() sdktrace.Status {
	status := s.ReadOnlySpan.Status()
	status.Description = cleanUTF8(status.Description)
	return status
}

func (s utf8Span) Attributes() []attribute.KeyValue { return cleanAttrs(s.ReadOnlySpan.Attributes()) }

func (s utf8Span) Events() []sdktrace.Event {
	events := slices.Clone(s.ReadOnlySpan.Events())
	for i := range events {
		events[i].Name = cleanUTF8(events[i].Name)
		events[i].Attributes = cleanAttrs(events[i].Attributes)
	}
	return events
}

func (s utf8Span) Links() []sdktrace.Link {
	links := slices.Clone(s.ReadOnlySpan.Links())
	for i := range links {
		links[i].Attributes = cleanAttrs(links[i].Attributes)
	}
	return links
}

func validSpan(s sdktrace.ReadOnlySpan) bool {
	return utf8.ValidString(s.Name()) && utf8.ValidString(s.Status().Description) && validAttrs(s.Attributes()) &&
		!slices.ContainsFunc(s.Events(), func(e sdktrace.Event) bool {
			return !utf8.ValidString(e.Name) || !validAttrs(e.Attributes)
		}) &&
		!slices.ContainsFunc(s.Links(), func(l sdktrace.Link) bool { return !validAttrs(l.Attributes) })
}

func validAttrs(attrs []attribute.KeyValue) bool {
	return !slices.ContainsFunc(attrs, func(kv attribute.KeyValue) bool {
		return !utf8.ValidString(string(kv.Key)) || !validValue(kv.Value)
	})
}

func validValue(v attribute.Value) bool {
	switch v.Type() {
	case attribute.STRING:
		return utf8.ValidString(v.AsString())
	case attribute.STRINGSLICE:
		return !slices.ContainsFunc(v.AsStringSlice(), func(s string) bool { return !utf8.ValidString(s) })
	case attribute.SLICE:
		return !slices.ContainsFunc(v.AsSlice(), func(e attribute.Value) bool { return !validValue(e) })
	case attribute.MAP:
		return validAttrs(v.AsMap())
	}
	return true
}

func cleanAttrs(attrs []attribute.KeyValue) []attribute.KeyValue {
	out := slices.Clone(attrs)
	for i, kv := range out {
		out[i] = attribute.KeyValue{Key: attribute.Key(cleanUTF8(string(kv.Key))), Value: cleanValue(kv.Value)}
	}
	return out
}

func cleanValue(v attribute.Value) attribute.Value {
	switch v.Type() {
	case attribute.STRING:
		return attribute.StringValue(cleanUTF8(v.AsString()))
	case attribute.STRINGSLICE:
		items := slices.Clone(v.AsStringSlice())
		for i := range items {
			items[i] = cleanUTF8(items[i])
		}
		return attribute.StringSliceValue(items)
	case attribute.SLICE:
		items := slices.Clone(v.AsSlice())
		for i := range items {
			items[i] = cleanValue(items[i])
		}
		return attribute.SliceValue(items...)
	case attribute.MAP:
		return attribute.MapValue(cleanAttrs(v.AsMap())...)
	}
	return v
}

func cleanUTF8(s string) string { return strings.ToValidUTF8(s, "?") }

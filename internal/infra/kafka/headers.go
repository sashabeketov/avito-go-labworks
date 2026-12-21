package kafka

import (
	"slices"
	"strings"

	"github.com/twmb/franz-go/pkg/kgo"
)

type headers struct {
	record *kgo.Record
}

func (h headers) Get(key string) string {
	for i := len(h.record.Headers) - 1; i >= 0; i-- {
		if strings.EqualFold(h.record.Headers[i].Key, key) {
			return string(h.record.Headers[i].Value)
		}
	}
	return ""
}

func (h headers) Keys() []string {
	keys := make([]string, 0, len(h.record.Headers))
	for _, header := range h.record.Headers {
		keys = append(keys, header.Key)
	}
	return keys
}

func (h headers) Set(key, value string) {
	h.record.Headers = slices.DeleteFunc(h.record.Headers, func(header kgo.RecordHeader) bool {
		return strings.EqualFold(header.Key, key)
	})
	h.record.Headers = append(h.record.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

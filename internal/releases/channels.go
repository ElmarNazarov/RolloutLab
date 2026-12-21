package releases

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"

	"github.com/linkedin/goavro/v2"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// MaxCorpusEntries bounds an old-format event corpus (RL-FR-16).
const MaxCorpusEntries = 10000

// validateChannelContract checks what the schema cannot: an Avro schema must compile and the
// corpus file must be a readable, bounded release file of JSON objects (RL-FR-16).
func (r *Registry) validateChannelContract(p string, c *Contract) error {
	ev := c.Event
	if ev == nil {
		return nil
	}
	if len(ev.AvroSchema) > 0 {
		if ev.Encoding != "avro" {
			return domain.E(domain.CodeInvalidInput, "%s: avroSchema requires encoding avro", p)
		}
		if _, err := goavro.NewCodec(string(ev.AvroSchema)); err != nil {
			return domain.E(domain.CodeInvalidInput, "%s: avroSchema: %v", p, err)
		}
	}
	if ev.Corpus != "" {
		if ev.Writes == "" {
			return domain.E(domain.CodeInvalidInput, "%s: corpus requires writes (the class of its payloads)", p)
		}
		if _, err := r.Corpus(ev.Corpus); err != nil {
			return domain.Wrap(domain.CodeOf(err), err, "%s: corpus", p)
		}
	}
	return nil
}

// Corpus reads an old-format event corpus: one JSON object per non-empty line.
func (r *Registry) Corpus(rel string) ([]map[string]any, error) {
	f, err := r.ReadFile(rel)
	if err != nil {
		return nil, err
	}
	return ParseCorpus(f.Data)
}

// ParseCorpus parses JSON lines of payload objects (numbers kept exact as json.Number).
func ParseCorpus(data []byte) ([]map[string]any, error) {
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), MaxFileBytes)
	line := 0
	for sc.Scan() {
		line++
		t := strings.TrimSpace(sc.Text())
		if t == "" {
			continue
		}
		if len(out) >= MaxCorpusEntries {
			return nil, domain.E(domain.CodeResourceLimit, "more than %d corpus entries", MaxCorpusEntries)
		}
		dec := json.NewDecoder(strings.NewReader(t))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil || m == nil {
			return nil, domain.E(domain.CodeInvalidInput, "line %d: not a JSON object", line)
		}
		if dec.More() {
			return nil, domain.E(domain.CodeInvalidInput, "line %d: more than one JSON value", line)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "corpus")
	}
	return out, nil
}

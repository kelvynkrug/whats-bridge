package rawmsg

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync"

	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// FromBaileys converts a raw_json written by a Baileys-based bridge (Baileys WAMessage passed through
// JSON.stringify) into the raw_json form of this package.
//
// It walks the JSON guided by the WebMessageInfo descriptor and:
//   - maps Baileys field names to the pinned proto (remoteJid to remoteJID, id to ID,
//     fileSha256 to fileSHA256...) by case-insensitive match;
//   - reads 64-bit integers given as a number, a string or a Long {low, high, unsigned};
//   - reads bytes given as base64, {type:'Buffer', data:[...] or base64} or an
//     index-keyed object (a serialized Uint8Array);
//   - keeps enums given by number or by name, dropping names the proto does not know;
//   - discards fields the proto does not have (participantAlt, addressingMode...).
//
// It does not need a logged in session, unlike whatsmeow's ParseWebMessage.
func FromBaileys(raw string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return "", fmt.Errorf("rawmsg: baileys json: %w", err)
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return "", fmt.Errorf("rawmsg: baileys json is not an object")
	}
	md := (&waWeb.WebMessageInfo{}).ProtoReflect().Descriptor()
	normalized := normalizeMessage(md, obj)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(normalized); err != nil {
		return "", fmt.Errorf("rawmsg: re-encode: %w", err)
	}
	wmi, err := Decode(buf.String())
	if err != nil {
		return "", err
	}
	return Marshal(wmi)
}

// fieldIndex finds a field by JSON name, proto name or case-insensitive match.
type fieldIndex struct {
	exact map[string]protoreflect.FieldDescriptor
	fold  map[string]protoreflect.FieldDescriptor
}

// fieldIndexes caches one fieldIndex per message descriptor.
var fieldIndexes sync.Map

// indexFor returns the (cached) field index of md.
func indexFor(md protoreflect.MessageDescriptor) *fieldIndex {
	if v, ok := fieldIndexes.Load(md.FullName()); ok {
		return v.(*fieldIndex)
	}
	idx := &fieldIndex{
		exact: map[string]protoreflect.FieldDescriptor{},
		fold:  map[string]protoreflect.FieldDescriptor{},
	}
	fields := md.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		idx.exact[fd.JSONName()] = fd
		idx.exact[string(fd.Name())] = fd
		for _, n := range []string{fd.JSONName(), string(fd.Name())} {
			if _, taken := idx.fold[strings.ToLower(n)]; !taken {
				idx.fold[strings.ToLower(n)] = fd
			}
		}
	}
	v, _ := fieldIndexes.LoadOrStore(md.FullName(), idx)
	return v.(*fieldIndex)
}

// lookup returns the field named key, or nil.
func (idx *fieldIndex) lookup(key string) protoreflect.FieldDescriptor {
	if fd, ok := idx.exact[key]; ok {
		return fd
	}
	return idx.fold[strings.ToLower(key)]
}

// normalizeMessage rewrites obj into protojson input for md.
func normalizeMessage(md protoreflect.MessageDescriptor, obj map[string]any) map[string]any {
	idx := indexFor(md)
	out := make(map[string]any, len(obj))
	for k, v := range obj {
		if v == nil {
			continue
		}
		fd := idx.lookup(k)
		if fd == nil {
			continue
		}
		if nv, ok := normalizeField(fd, v); ok {
			out[fd.JSONName()] = nv
		}
	}
	return out
}

// normalizeField handles map, repeated and singular fields.
func normalizeField(fd protoreflect.FieldDescriptor, v any) (any, bool) {
	switch {
	case fd.IsMap():
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		out := make(map[string]any, len(m))
		for k, mv := range m {
			if nv, ok := normalizeSingular(fd.MapValue(), mv); ok {
				out[k] = nv
			}
		}
		return out, true
	case fd.IsList():
		list, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]any, 0, len(list))
		for _, item := range list {
			if nv, ok := normalizeSingular(fd, item); ok {
				out = append(out, nv)
			}
		}
		return out, true
	}
	return normalizeSingular(fd, v)
}

// normalizeSingular converts one value of fd's kind into what protojson accepts.
func normalizeSingular(fd protoreflect.FieldDescriptor, v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	switch fd.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		return normalizeMessage(fd.Message(), obj), true

	case protoreflect.BytesKind:
		b, ok := toBytes(v)
		if !ok {
			return nil, false
		}
		return base64.StdEncoding.EncodeToString(b), true

	case protoreflect.EnumKind:
		switch t := v.(type) {
		case json.Number:
			n, ok := toInteger(t)
			if !ok || !n.IsInt64() || n.Int64() < math.MinInt32 || n.Int64() > math.MaxInt32 {
				return nil, false
			}
			return json.Number(n.String()), true
		case string:
			if fd.Enum().Values().ByName(protoreflect.Name(t)) == nil {
				return nil, false
			}
			return t, true
		}
		return nil, false

	case protoreflect.BoolKind:
		b, ok := v.(bool)
		return b, ok

	case protoreflect.StringKind:
		s, ok := v.(string)
		return s, ok

	case protoreflect.FloatKind, protoreflect.DoubleKind:
		switch t := v.(type) {
		case json.Number:
			return t, true
		case string:
			if _, err := strconv.ParseFloat(t, 64); err == nil || t == "NaN" || t == "Infinity" || t == "-Infinity" {
				return t, true
			}
		}
		return nil, false

	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return integerIn(v, big.NewInt(math.MinInt32), big.NewInt(math.MaxInt32), false)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return integerIn(v, big.NewInt(0), big.NewInt(math.MaxUint32), false)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return integerIn(v, big.NewInt(math.MinInt64), big.NewInt(math.MaxInt64), true)
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return integerIn(v, big.NewInt(0), new(big.Int).SetUint64(math.MaxUint64), true)
	}
	return nil, false
}

// integerIn converts v into an integer within [lo, hi]. 64-bit values are emitted as
// strings, which protojson accepts and which keeps them exact.
func integerIn(v any, lo, hi *big.Int, quoted bool) (any, bool) {
	n, ok := toInteger(v)
	if !ok || n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
		return nil, false
	}
	if quoted {
		return n.String(), true
	}
	return json.Number(n.String()), true
}

// toInteger reads an integer from a JSON number, a decimal string or a Long object
// {low, high, unsigned} (long.js, as JSON.stringify leaves it).
func toInteger(v any) (*big.Int, bool) {
	switch t := v.(type) {
	case json.Number:
		return parseInteger(string(t))
	case string:
		return parseInteger(strings.TrimSpace(t))
	case map[string]any:
		low, okLow := t["low"].(json.Number)
		high, okHigh := t["high"].(json.Number)
		if !okLow || !okHigh {
			return nil, false
		}
		l, err1 := strconv.ParseInt(string(low), 10, 64)
		h, err2 := strconv.ParseInt(string(high), 10, 64)
		if err1 != nil || err2 != nil {
			return nil, false
		}
		bits := uint64(uint32(l)) | uint64(uint32(h))<<32
		if unsigned, _ := t["unsigned"].(bool); unsigned {
			return new(big.Int).SetUint64(bits), true
		}
		return big.NewInt(int64(bits)), true
	}
	return nil, false
}

// parseInteger parses a decimal integer, also accepting an integral float ("1.8e9").
func parseInteger(s string) (*big.Int, bool) {
	if s == "" {
		return nil, false
	}
	if n, ok := new(big.Int).SetString(s, 10); ok {
		return n, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f != math.Trunc(f) {
		return nil, false
	}
	n, _ := big.NewFloat(f).Int(nil)
	return n, true
}

// toBytes reads bytes from base64 text, a Node Buffer serialized by JSON.stringify
// ({type:'Buffer', data:[...]}) or by Baileys' BufferJSON ({type:'Buffer', data:'base64'}),
// an index-keyed object (a serialized Uint8Array) or an array of byte values.
func toBytes(v any) ([]byte, bool) {
	switch t := v.(type) {
	case string:
		return decodeBase64(t)
	case []any:
		return byteArray(t)
	case map[string]any:
		if typ, _ := t["type"].(string); typ == "Buffer" {
			switch data := t["data"].(type) {
			case []any:
				return byteArray(data)
			case string:
				return decodeBase64(data)
			}
			return nil, false
		}
		out := make([]byte, len(t))
		for k, val := range t {
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			b, ok := byteValue(val)
			if !ok {
				return nil, false
			}
			out[i] = b
		}
		return out, true
	}
	return nil, false
}

// decodeBase64 accepts standard and URL alphabets, padded or not.
func decodeBase64(s string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, true
		}
	}
	return nil, false
}

// byteArray converts a JSON array of numbers 0..255 into bytes.
func byteArray(list []any) ([]byte, bool) {
	out := make([]byte, len(list))
	for i, item := range list {
		b, ok := byteValue(item)
		if !ok {
			return nil, false
		}
		out[i] = b
	}
	return out, true
}

// byteValue reads one byte from a JSON number.
func byteValue(v any) (byte, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(string(n))
	if err != nil || i < 0 || i > 255 {
		return 0, false
	}
	return byte(i), true
}

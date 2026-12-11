package rawmsg

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// canonical parses JSON into a generic value for order and whitespace insensitive comparison.
func canonical(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("invalid json %q: %v", s, err)
	}
	return v
}

// TestFromBaileysGolden converts every testdata/baileys/*.input.json and compares with
// the matching .golden.json. Run with -update to regenerate after a reviewed change.
func TestFromBaileysGolden(t *testing.T) {
	inputs, err := filepath.Glob("testdata/baileys/*.input.json")
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, in := range inputs {
		name := strings.TrimSuffix(filepath.Base(in), ".input.json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(in)
			if err != nil {
				t.Fatal(err)
			}
			got, err := FromBaileys(string(raw))
			if err != nil {
				t.Fatalf("FromBaileys: %v", err)
			}
			golden := strings.TrimSuffix(in, ".input.json") + ".golden.json"
			if *update {
				b, _ := json.MarshalIndent(canonical(t, got), "", "  ")
				if err := os.WriteFile(golden, append(b, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("missing golden (run with -update): %v", err)
			}
			if !reflect.DeepEqual(canonical(t, got), canonical(t, string(want))) {
				t.Fatalf("mismatch\n got: %s\nwant: %s", got, want)
			}
			// The new form is a fixed point: converting it again changes nothing.
			again, err := FromBaileys(got)
			if err != nil || again != got {
				t.Fatalf("not idempotent: %v\n%s\n%s", err, got, again)
			}
			if _, err := Decode(got); err != nil {
				t.Fatalf("decode: %v", err)
			}
		})
	}
}

// at reads a nested value from parsed JSON by keys.
func at(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func TestFromBaileysSQLPathsAndValues(t *testing.T) {
	cases := []struct {
		name string
		in   string
		path []string
		want any
	}{
		{"enum name becomes number", `{"message":{"protocolMessage":{"type":"MESSAGE_EDIT"}}}`, []string{"message", "protocolMessage", "type"}, float64(14)},
		{"revoke keeps explicit zero", `{"message":{"protocolMessage":{"type":"REVOKE"}}}`, []string{"message", "protocolMessage", "type"}, float64(0)},
		{"association by name", `{"message":{"messageContextInfo":{"messageAssociation":{"associationType":"MOTION_PHOTO"}}}}`, []string{"message", "messageContextInfo", "messageAssociation", "associationType"}, float64(12)},
		{"number timestamp", `{"messageTimestamp":1800000000}`, []string{"messageTimestamp"}, "1800000000"},
		{"string timestamp", `{"messageTimestamp":"1800000000"}`, []string{"messageTimestamp"}, "1800000000"},
		{"long timestamp", `{"messageTimestamp":{"low":1800000000,"high":0,"unsigned":true}}`, []string{"messageTimestamp"}, "1800000000"},
		{"long with sign bit in low", `{"messageTimestamp":{"low":-1294967296,"high":0,"unsigned":true}}`, []string{"messageTimestamp"}, "3000000000"},
		{"float integral timestamp", `{"messageTimestamp":1.8e9}`, []string{"messageTimestamp"}, "1800000000"},
		{"key renamed", `{"key":{"remoteJid":"a@s.whatsapp.net","id":"X"}}`, []string{"key", "remoteJID"}, "a@s.whatsapp.net"},
		{"key id renamed", `{"key":{"remoteJid":"a@s.whatsapp.net","id":"X"}}`, []string{"key", "ID"}, "X"},
		{"buffer array", `{"message":{"imageMessage":{"mediaKey":{"type":"Buffer","data":[1,2,3]}}}}`, []string{"message", "imageMessage", "mediaKey"}, "AQID"},
		{"buffer base64", `{"message":{"imageMessage":{"mediaKey":{"type":"Buffer","data":"AQID"}}}}`, []string{"message", "imageMessage", "mediaKey"}, "AQID"},
		{"uint8array object", `{"message":{"imageMessage":{"mediaKey":{"0":1,"1":2,"2":3}}}}`, []string{"message", "imageMessage", "mediaKey"}, "AQID"},
		{"url base64", `{"message":{"imageMessage":{"mediaKey":"-_8"}}}`, []string{"message", "imageMessage", "mediaKey"}, "+/8="},
		{"unknown enum name dropped", `{"message":{"protocolMessage":{"type":"FROM_THE_FUTURE"}}}`, []string{"message", "protocolMessage", "type"}, nil},
		{"unknown key fields dropped", `{"key":{"id":"x","participantAlt":"1@lid","addressingMode":"lid"}}`, []string{"key", "participantAlt"}, nil},
		{"bad bytes dropped", `{"message":{"imageMessage":{"mediaKey":{"type":"Buffer","data":[999]}}}}`, []string{"message", "imageMessage", "mediaKey"}, nil},
		{"wrong type dropped", `{"pushName":42,"messageTimestamp":"soon"}`, []string{"pushName"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := FromBaileys(c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := at(canonical(t, out), c.path...); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%v = %#v, want %#v (out %s)", c.path, got, c.want, out)
			}
		})
	}
}

func TestFromBaileysRejectsNonObjects(t *testing.T) {
	for _, in := range []string{"", "{nao e json", "[]", `"x"`, "null"} {
		if _, err := FromBaileys(in); err == nil {
			t.Errorf("%q: expected error", in)
		}
	}
}

func TestDecodeFromBaileysFields(t *testing.T) {
	raw, err := os.ReadFile("testdata/baileys/image-buffer.input.json")
	if err != nil {
		t.Fatal(err)
	}
	out, err := FromBaileys(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	wmi, err := Decode(out)
	if err != nil {
		t.Fatal(err)
	}
	img := wmi.GetMessage().GetImageMessage()
	if wmi.GetKey().GetID() != "enviada" || !wmi.GetKey().GetFromMe() || wmi.GetMessageTimestamp() != 1800000000 {
		t.Fatalf("key/ts = %v", wmi.GetKey())
	}
	if !reflect.DeepEqual(img.GetMediaKey(), []byte{1, 2, 3, 4}) || !reflect.DeepEqual(img.GetFileSHA256(), []byte{1, 2, 3, 4}) ||
		!reflect.DeepEqual(img.GetFileEncSHA256(), []byte{9, 8, 7}) || img.GetFileLength() != 2048 ||
		img.GetURL() != "https://mmg.whatsapp.net/x" || img.GetDirectPath() != "/v/t62/x" || img.GetCaption() != "foto do contrato" {
		t.Fatalf("image = %v", img)
	}
}

func TestEncode(t *testing.T) {
	ana, _ := types.ParseJID("5551999998888@s.whatsapp.net")
	group, _ := types.ParseJID("120363000000000001@g.us")
	bia, _ := types.ParseJID("5551977776666:12@s.whatsapp.net")
	ts := time.Unix(1_800_000_000, 0)

	cases := []struct {
		name string
		info types.MessageInfo
		msg  *waE2E.Message
		want string
	}{
		{
			name: "direct text",
			info: types.MessageInfo{MessageSource: types.MessageSource{Chat: ana, Sender: ana}, ID: "m1", Timestamp: ts, PushName: "Ana"},
			msg:  &waE2E.Message{Conversation: proto.String("oi")},
			want: `{"key":{"remoteJID":"5551999998888@s.whatsapp.net","fromMe":false,"ID":"m1"},"message":{"conversation":"oi"},"messageTimestamp":"1800000000","pushName":"Ana"}`,
		},
		{
			name: "group keeps participant without device",
			info: types.MessageInfo{MessageSource: types.MessageSource{Chat: group, Sender: bia, IsGroup: true}, ID: "g1", Timestamp: ts},
			msg:  &waE2E.Message{Conversation: proto.String("oi")},
			want: `{"key":{"remoteJID":"120363000000000001@g.us","fromMe":false,"ID":"g1","participant":"5551977776666@s.whatsapp.net"},"message":{"conversation":"oi"},"messageTimestamp":"1800000000"}`,
		},
		{
			name: "view once stays wrapped",
			info: types.MessageInfo{MessageSource: types.MessageSource{Chat: ana, Sender: ana, IsFromMe: true}, ID: "vo", Timestamp: ts},
			msg: &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{
				ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"), ViewOnce: proto.Bool(true), MediaKey: []byte{1, 2, 3}},
			}}},
			want: `{"key":{"remoteJID":"5551999998888@s.whatsapp.net","fromMe":true,"ID":"vo"},"message":{"viewOnceMessageV2":{"message":{"imageMessage":{"mimetype":"image/jpeg","mediaKey":"AQID","viewOnce":true}}}},"messageTimestamp":"1800000000"}`,
		},
		{
			name: "revoke type is a number",
			info: types.MessageInfo{MessageSource: types.MessageSource{Chat: ana, Sender: ana}, ID: "r1", Timestamp: ts},
			msg: &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
				Type: waE2E.ProtocolMessage_REVOKE.Enum(),
				Key:  nil,
			}},
			want: `{"key":{"remoteJID":"5551999998888@s.whatsapp.net","fromMe":false,"ID":"r1"},"message":{"protocolMessage":{"type":0}},"messageTimestamp":"1800000000"}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Encode(&c.info, c.msg)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("\n got: %s\nwant: %s", got, c.want)
			}
		})
	}
	if _, err := Encode(nil, nil); err == nil {
		t.Fatal("nil info must fail")
	}
}

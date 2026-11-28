package e2e

import "testing"

// assistantTexts shape regressions. The live gate in TestMain skips the whole
// package without E2E_LIVE=1, so these run inside any live invocation — they
// need no VM. They exist because the I-2 strict assertion failed once against
// a real OpenCode V2 payload whose messages are discriminated by
// type:"assistant" with content:[{type:"text",…}], not the v1 info.role/parts
// shape.

const v1WithParts = `[
  {"info":{"id":"m1","role":"user","sessionID":"s1"},
   "parts":[{"id":"p1","messageID":"m1","type":"text","text":"PING"}]},
  {"info":{"id":"m2","role":"assistant","sessionID":"s1"},
   "parts":[
     {"id":"p2","messageID":"m2","type":"step-start"},
     {"id":"p3","messageID":"m2","type":"text","text":"stub-llm: no PONG in last user message"},
     {"id":"p4","messageID":"m2","type":"step-finish"}
   ]}
]`

const v1Flat = `[
  {"id":"m1","role":"user","parts":[{"type":"text","text":"PING"}]},
  {"id":"m2","role":"assistant","parts":[{"type":"text","text":"stub-llm: no PONG in last user message"}]}
]`

const v2Page = `{"data":{"items":[
  {"type":"user","id":"m1","text":"PING"},
  {"type":"assistant","id":"m2","content":[
    {"type":"reasoning","text":"thinking…"},
    {"type":"tool","id":"t1","name":"read"},
    {"type":"text","text":"stub-llm: no PONG in last user message"}
  ]}
],"cursor":{"next":"abc"}}}`

const v2DataArray = `{"data":[
  {"type":"user","id":"m1","content":[{"type":"text","text":"PING"}]},
  {"type":"assistant","id":"m2","content":[{"type":"text","text":"stub-llm: no PONG in last user message"}]}
]}`

func TestAssistantTextsShapes(t *testing.T) {
	const want = "stub-llm: no PONG in last user message"
	for name, payload := range map[string]string{
		"v1-withparts": v1WithParts,
		"v1-flat":      v1Flat,
		"v2-page":      v2Page,
		"v2-dataarray": v2DataArray,
	} {
		got := assistantTexts([]byte(payload))
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: assistantTexts = %q, want exactly [%q]", name, got, want)
		}
	}
}

func TestAssistantTextsIgnoresUserEcho(t *testing.T) {
	// The assertion only means something if the user message echoing the
	// sentinel can never satisfy it.
	payload := `[{"info":{"role":"user"},"parts":[{"type":"text","text":"PONG please"}]}]`
	if got := assistantTexts([]byte(payload)); len(got) != 0 {
		t.Errorf("assistantTexts = %q, want nothing from a user-only list", got)
	}
}

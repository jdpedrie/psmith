package gamemaster

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jdpedrie/psmith/pluginapi"
	"github.com/jdpedrie/psmith/pluginapi/host"
	"github.com/jdpedrie/psmith/plugins/game_master/engine"
)

// quietInit is a campaign whose choices only ever move unrest, so the
// treasury changes solely through clocks and can be asserted exactly
// whatever the dice do. %s takes extra top-level fields.
func quietInit(extraTop, scenarioTail string) string {
	return `{
  "kind": "initialize",` + extraTop + `
  "scenario": {
    "title": "The Lean Winter", "role": "Margrave", "premise": "p", "date_label": "Late Autumn",
    "resources": [
      {"id":"treasury","label":"Treasury","start":60,"min":0,"max":200},
      {"id":"unrest","label":"Unrest","start":50,"min":0,"max":100}
    ],
    "ratings": [{"id":"guile","label":"Guile","start":4,"min":0,"max":10}],
    ` + scenarioTail + `
    "hidden_facts": ["The reeve is skimming."],
    "opening_situation": {"id":"granary","title":"The Empty Granary","body":"b","choices":[
      {"id":"A","label":"Ration","rating":"guile","difficulty":"moderate","stakes":"minor","advances":"unrest","costs":"unrest"},
      {"id":"B","label":"Feast","rating":"guile","difficulty":"hard","stakes":"minor","advances":"unrest","costs":"unrest"}
    ]}
  }
}`
}

const (
	survivable = `"loss_when":[{"stat":"treasury","op":"<=","value":0,"label":"Bankrupt"}],"turn_limit":12,`
	oneTurn    = `"loss_when":[{"stat":"treasury","op":"<=","value":0,"label":"Bankrupt"}],"turn_limit":1,`
	doomed     = `"loss_when":[{"stat":"treasury","op":"<=","value":200,"label":"The creditors foreclose"}],"turn_limit":12,`

	famineClock = `"start_clocks":[{"id":"famine","label":"Famine","length":"short","weight":"minor","drains":"treasury","strikes":"treasury","ominous":true}],`

	quietNext = `"next_situation":{"id":"s2","title":"The Thaw","body":"b","choices":[
      {"id":"A","label":"Wait","rating":"guile","difficulty":"easy","stakes":"minor","advances":"unrest","costs":"unrest"},
      {"id":"B","label":"Act","rating":"guile","difficulty":"easy","stakes":"minor","advances":"unrest","costs":"unrest"}]}`
)

func startCampaign(t *testing.T, input string) (*gameMaster, *stubStateStore) {
	t.Helper()
	g := newGameForTest(t, "")
	if _, err := g.ExecuteTool(gameCtx(&stubStateStore{}), "game_commit_turn", json.RawMessage(input)); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return nextTurn(t, g)
}

func commit(t *testing.T, g *gameMaster, store *stubStateStore, input string) map[string]any {
	t.Helper()
	res, err := g.ExecuteTool(gameCtx(store), "game_commit_turn", json.RawMessage(input))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func pendingState(t *testing.T, g *gameMaster) engine.State {
	t.Helper()
	raw, _, ok := g.PendingPluginState()
	if !ok {
		t.Fatal("no pending state")
	}
	var st engine.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func storeWith(t *testing.T, st engine.State) *stubStateStore {
	t.Helper()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	return &stubStateStore{state: raw, version: st.Meta.StateVersion}
}

func TestGameMaster_MalformedConfigIsRejected(t *testing.T) {
	t.Parallel()
	_, err := newGameMaster(json.RawMessage(`{"show_odds":"yes"`))
	if err == nil || !strings.Contains(err.Error(), "game_master: parse config") {
		t.Errorf("got %v", err)
	}
}

func TestGameMaster_SystemPromptTeachesTheEngineVocabulary(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")
	if got := g.PrependSystemMessage(); got != "" {
		t.Errorf("prepend = %q, want empty", got)
	}
	prompt := g.AppendSystemMessage()
	for _, want := range append(append(engine.DifficultyNames(), engine.StakesNames()...),
		"game_commit_turn", "game_price_action", "expected_state_version", "start_clocks", "resolve_clocks") {
		if !strings.Contains(prompt, want) {
			t.Errorf("system prompt does not mention %q", want)
		}
	}
	if got := g.StreamingTags(); got != nil {
		t.Errorf("StreamingTags = %v, want none", got)
	}
}

func TestGameMaster_UnknownTool(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")
	_, err := g.ExecuteTool(gameCtx(&stubStateStore{}), "game_cheat", nil)
	if err == nil || !strings.Contains(err.Error(), `unknown tool "game_cheat"`) {
		t.Errorf("got %v", err)
	}
}

func TestGameMaster_InspectReportsPublicStateOnly(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")
	_, err := g.ExecuteTool(gameCtx(&stubStateStore{}), "game_inspect", nil)
	if err == nil || !strings.Contains(err.Error(), "no campaign has been started") {
		t.Fatalf("inspect before a campaign: got %v", err)
	}

	g, store := startCampaign(t, quietInit("", survivable))
	res, err := g.ExecuteTool(gameCtx(store), "game_inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Phase  string        `json:"phase"`
		Turn   int           `json:"turn"`
		Public engine.Public `json:"public"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Phase != string(engine.PhaseAwaitingActer) || out.Turn != 1 {
		t.Errorf("phase/turn = %q/%d", out.Phase, out.Turn)
	}
	if out.Public.Resources["treasury"] != 60 || out.Public.Situation == nil || out.Public.Situation.ID != "granary" {
		t.Errorf("public = %+v", out.Public)
	}
	if strings.Contains(string(res.Output), "skimming") {
		t.Error("inspect must not carry director-only facts")
	}
	if _, _, pending := g.PendingPluginState(); pending {
		t.Error("inspect must not commit state")
	}
}

func TestGameMaster_StoredStateProblemsSurface(t *testing.T) {
	t.Parallel()
	valid := pendingStateAfterInit(t)

	futureSchema := valid
	futureSchema.Meta.SchemaVersion = engine.SchemaVersion + 1
	noSchema := valid
	noSchema.Meta.SchemaVersion = 0

	for _, tc := range []struct {
		name    string
		store   *stubStateStore
		wantErr string
	}{
		{"store failure", &stubStateStore{loadErr: errors.New("connection refused")}, "game_master: load state: connection refused"},
		{"unreadable blob", &stubStateStore{state: json.RawMessage(`{"meta":"oops"}`)}, "stored state is unreadable"},
		{"missing schema version", storeWith(t, noSchema), "missing schema_version"},
		{"newer schema", storeWith(t, futureSchema), "newer than this build understands"},
	} {
		for _, tool := range []struct{ name, input string }{
			{"game_inspect", `{}`},
			{"game_price_action", `{"summary":"x","rating":"guile","difficulty":"easy","stakes":"minor","advances":"unrest","costs":"unrest"}`},
			{"game_commit_turn", `{"kind":"resolve","choice_id":"A"}`},
		} {
			t.Run(tc.name+"/"+tool.name, func(t *testing.T) {
				t.Parallel()
				g := newGameForTest(t, "")
				_, err := g.ExecuteTool(gameCtx(tc.store), tool.name, json.RawMessage(tool.input))
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want it to contain %q", err, tc.wantErr)
				}
				if _, _, pending := g.PendingPluginState(); pending {
					t.Error("a failed call must not leave pending state")
				}
			})
		}
	}
}

func pendingStateAfterInit(t *testing.T) engine.State {
	t.Helper()
	g := newGameForTest(t, "")
	if _, err := g.ExecuteTool(gameCtx(&stubStateStore{}), "game_commit_turn", json.RawMessage(quietInit("", survivable))); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return pendingState(t, g)
}

func TestGameMaster_MalformedToolInput(t *testing.T) {
	t.Parallel()
	g, store := startCampaign(t, quietInit("", survivable))
	for _, tool := range []string{"game_commit_turn", "game_price_action"} {
		_, err := g.ExecuteTool(gameCtx(store), tool, json.RawMessage(`{"kind":`))
		if err == nil || !strings.Contains(err.Error(), "game_master: parse input") {
			t.Errorf("%s: got %v", tool, err)
		}
	}
}

func TestGameMaster_InitializeRejections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, wantErr string
	}{
		{"no scenario", `{"kind":"initialize"}`, "initialize requires a scenario"},
		{"resolving a clock that is not running", quietInit(`"resolve_clocks":["plague"],`, survivable), `no running clock "plague" to resolve`},
		{"clock with an invented length", quietInit(`"start_clocks":[{"id":"c","label":"C","length":"eternal","weight":"minor","drains":"treasury","strikes":"treasury"}],`, survivable), `unknown length "eternal"`},
		{"same clock started twice", quietInit(`"start_clocks":[
			{"id":"c","label":"C","length":"short","weight":"minor","drains":"treasury","strikes":"treasury"},
			{"id":"C","label":"C again","length":"short","weight":"minor","drains":"treasury","strikes":"treasury"}],`, survivable), `clock "C" is already running`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGameForTest(t, "")
			_, err := g.ExecuteTool(gameCtx(&stubStateStore{}), "game_commit_turn", json.RawMessage(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want it to contain %q", err, tc.wantErr)
			}
			if _, _, pending := g.PendingPluginState(); pending {
				t.Error("a rejected initialize must not commit a campaign")
			}
		})
	}
}

func TestGameMaster_ResolveRejections(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, wantErr string
	}{
		{"choice not on the table", `{"kind":"resolve","choice_id":"Z",` + quietNext + `}`, `choice "Z" is not on the table (legal: A, B)`},
		{"improvised action with invented tags", `{"kind":"resolve","improvised_action":{"label":"x","rating":"guile","difficulty":"effortless","stakes":"minor","advances":"unrest","costs":"unrest"},` + quietNext + `}`, "unknown difficulty"},
		{"no next situation", `{"kind":"resolve","choice_id":"A"}`, "resolve requires next_situation unless the campaign ended"},
		{"next situation with one choice", `{"kind":"resolve","choice_id":"A","next_situation":{"id":"s2","title":"t","body":"b","choices":[
			{"id":"A","label":"Wait","rating":"guile","difficulty":"easy","stakes":"minor","advances":"unrest","costs":"unrest"}]}}`, `next_situation: situation "s2": at least two choices are required`},
		{"resolving a clock that is not running", `{"kind":"resolve","choice_id":"A","resolve_clocks":["plague"],` + quietNext + `}`, `no running clock "plague" to resolve`},
		{"restarting a running clock", `{"kind":"resolve","choice_id":"A","start_clocks":[{"id":"FAMINE","label":"Famine","length":"short","weight":"minor","drains":"treasury","strikes":"treasury"}],` + quietNext + `}`, `clock "FAMINE" is already running`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, store := startCampaign(t, quietInit(famineClock, survivable))
			_, err := g.ExecuteTool(gameCtx(store), "game_commit_turn", json.RawMessage(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %v, want it to contain %q", err, tc.wantErr)
			}
			if _, _, pending := g.PendingPluginState(); pending {
				t.Error("a rejected resolve must not advance the campaign")
			}
		})
	}
}

func TestGameMaster_ClockBleedsThenComesDue(t *testing.T) {
	t.Parallel()
	g, store := startCampaign(t, quietInit(famineClock, survivable))

	out := commit(t, g, store, `{"kind":"resolve","choice_id":"A",`+quietNext+`}`)
	if !reflect.DeepEqual(out["ongoing_pressure"], map[string]any{"treasury": float64(-1)}) {
		t.Errorf("turn 1 ongoing_pressure = %v", out["ongoing_pressure"])
	}
	if _, fired := out["clock_events"]; fired {
		t.Errorf("clock should still be running, got events %v", out["clock_events"])
	}
	st := pendingState(t, g)
	if st.Public.Resources["treasury"] != 59 || len(st.Public.Clocks) != 1 || st.Public.Clocks[0].Remaining != 1 {
		t.Fatalf("after turn 1: treasury %d clocks %+v", st.Public.Resources["treasury"], st.Public.Clocks)
	}

	// One turn left renders in the singular, flagged as bad news.
	parts := g.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(g.TransformAssistantContent("Snow."))}, "assistant")
	var panel, resolution string
	for _, p := range parts {
		if p.Fragment != nil && p.Fragment.Component == "key_value" {
			panel = string(p.Fragment.Props)
		}
		if p.Fragment == nil && strings.HasPrefix(p.Text, "_Ration: rolled ") {
			resolution = p.Text
		}
	}
	if !strings.Contains(panel, `{"key":"Famine ⚠","value":"1 turn"}`) {
		t.Errorf("panel = %s", panel)
	}
	if !strings.Contains(resolution, "ongoing pressure: Treasury -1") || !strings.HasSuffix(resolution, "_") {
		t.Errorf("resolution line = %q", resolution)
	}

	g, store = nextTurn(t, g)
	out = commit(t, g, store, `{"kind":"resolve","choice_id":"B","expected_state_version":2,`+
		strings.Replace(quietNext, `"id":"s2"`, `"id":"s3"`, 1)+`}`)
	if !reflect.DeepEqual(out["clock_events"], []any{"Famine came due."}) {
		t.Errorf("turn 2 clock_events = %v", out["clock_events"])
	}
	if !reflect.DeepEqual(out["ongoing_pressure"], map[string]any{"treasury": float64(-4)}) {
		t.Errorf("turn 2 ongoing_pressure = %v (final drain plus payload)", out["ongoing_pressure"])
	}
	st = pendingState(t, g)
	if st.Public.Resources["treasury"] != 55 || len(st.Public.Clocks) != 0 {
		t.Errorf("after turn 2: treasury %d clocks %+v", st.Public.Resources["treasury"], st.Public.Clocks)
	}
	if _, over := out["campaign_over"]; over {
		t.Error("the campaign should still be running")
	}
}

func TestGameMaster_ResolvingAClockSkipsItsPayload(t *testing.T) {
	t.Parallel()
	g, store := startCampaign(t, quietInit(famineClock, survivable))
	out := commit(t, g, store, `{"kind":"resolve","choice_id":"A","resolve_clocks":["Famine"],
		"start_clocks":[{"id":"thaw","label":"Spring floods","length":"long","weight":"major","drains":"unrest","strikes":"treasury"}],`+quietNext+`}`)

	st := pendingState(t, g)
	if st.Public.Resources["treasury"] != 59 {
		t.Errorf("treasury = %d, want 59: this turn's drain lands, the payload never does", st.Public.Resources["treasury"])
	}
	want := []engine.Clock{{ID: "thaw", Label: "Spring floods", Remaining: 7,
		Drain: map[string]int{"unrest": -5}, Payload: map[string]int{"treasury": -15}}}
	if !reflect.DeepEqual(st.Public.Clocks, want) {
		t.Errorf("clocks = %+v, want %+v", st.Public.Clocks, want)
	}
	if _, fired := out["clock_events"]; fired {
		t.Errorf("a resolved clock must not come due, got %v", out["clock_events"])
	}
}

func TestGameMaster_TurnLimitEndsInVictory(t *testing.T) {
	t.Parallel()
	g, store := startCampaign(t, quietInit("", oneTurn))
	out := commit(t, g, store, `{"kind":"resolve","choice_id":"A"}`)
	if out["campaign_over"] != true || out["victory"] != true || out["ending"] != "Survived to the end of the campaign" {
		t.Fatalf("out = %v", out)
	}

	content := g.TransformAssistantContent("The snows break.")
	var block gameBlock
	body := content[strings.Index(content, gameOpenTag)+len(gameOpenTag) : strings.Index(content, gameCloseTag)]
	if err := json.Unmarshal([]byte(body), &block); err != nil {
		t.Fatal(err)
	}
	if block.Ending != "Survived to the end of the campaign" || !block.Victory || len(block.Choices) != 0 || block.Situation != "" {
		t.Errorf("block = %+v", block)
	}
	parts := g.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(content)}, "assistant")
	last := parts[len(parts)-1]
	if last.Text != "**Victory — Survived to the end of the campaign**" {
		t.Errorf("last part = %+v", last)
	}
	for _, p := range parts {
		if p.Fragment != nil && p.Fragment.Component == "choice_list" {
			t.Error("a finished campaign must not offer choices")
		}
	}

	// The next send sees a finished campaign and refuses to play on.
	g, store = nextTurn(t, g)
	_, err := g.ExecuteTool(gameCtx(store), "game_commit_turn", json.RawMessage(`{"kind":"resolve","choice_id":"A"}`))
	if err == nil || !strings.Contains(err.Error(), "this campaign ended on turn 2") {
		t.Errorf("resolve after the end: got %v", err)
	}
	_, err = g.ExecuteTool(gameCtx(store), "game_price_action", json.RawMessage(
		`{"summary":"x","rating":"guile","difficulty":"easy","stakes":"minor","advances":"unrest","costs":"unrest"}`))
	if err == nil || !strings.Contains(err.Error(), "this campaign has ended") {
		t.Errorf("price after the end: got %v", err)
	}
}

func TestGameMaster_LossConditionEndsInDefeat(t *testing.T) {
	t.Parallel()
	g, store := startCampaign(t, quietInit("", doomed))
	out := commit(t, g, store, `{"kind":"resolve","choice_id":"B"}`)
	if out["campaign_over"] != true || out["victory"] != false || out["ending"] != "The creditors foreclose" {
		t.Fatalf("out = %v", out)
	}
	parts := g.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(g.TransformAssistantContent("Ruin."))}, "assistant")
	if last := parts[len(parts)-1]; last.Text != "**Defeat — The creditors foreclose**" {
		t.Errorf("last part = %+v", last)
	}
}

func TestGameMaster_ShowRollsOffHidesTheResolution(t *testing.T) {
	t.Parallel()
	first := newGameForTest(t, "")
	if _, err := first.ExecuteTool(gameCtx(&stubStateStore{}), "game_commit_turn", json.RawMessage(quietInit("", survivable))); err != nil {
		t.Fatal(err)
	}
	state, version, _ := first.PendingPluginState()

	for _, tc := range []struct {
		cfg  string
		want bool
	}{
		{`{"show_rolls":false}`, false},
		{`{"show_rolls":true}`, true},
	} {
		g := newGameForTest(t, tc.cfg)
		commit(t, g, &stubStateStore{state: state, version: version}, `{"kind":"resolve","choice_id":"A",`+quietNext+`}`)
		got := strings.Contains(g.TransformAssistantContent("x"), `"resolution":["Ration: rolled `)
		if got != tc.want {
			t.Errorf("cfg %s: resolution present = %v, want %v", tc.cfg, got, tc.want)
		}
	}
}

func TestGameMaster_BuildTurnContext(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")

	if got, err := g.BuildTurnContext(context.Background(), pluginapi.TurnInfo{}); got != "" || err != nil {
		t.Errorf("no store: %q, %v", got, err)
	}
	if got, err := g.BuildTurnContext(gameCtx(&stubStateStore{}), pluginapi.TurnInfo{}); got != "" || err != nil {
		t.Errorf("no campaign yet: %q, %v", got, err)
	}
	if got, err := g.BuildTurnContext(gameCtx(&stubStateStore{state: json.RawMessage(`[]`)}), pluginapi.TurnInfo{}); got != "" || err == nil {
		t.Errorf("unreadable state: %q, %v", got, err)
	}

	st := engine.State{
		Meta: engine.Meta{SchemaVersion: 1, StateVersion: 8, Turn: 8, DateLabel: "Deep Winter"},
		Public: engine.Public{
			Role:      "Margrave",
			Resources: map[string]int{"unrest": 20, "treasury": 41},
			Ratings:   map[string]int{"standing": 5, "guile": 4},
			Labels:    map[string]string{"treasury": "Treasury", "guile": "Guile"},
			Clocks:    []engine.Clock{{ID: "debt", Label: "The creditors call in", Remaining: 3}},
			Situation: &engine.Situation{ID: "tithe", Title: "The Reeve's Books", Choices: []engine.Choice{
				{ID: "A", Label: "Audit quietly"}, {ID: "B", Label: "Hang the reeve"},
			}},
		},
		Director: engine.Director{HiddenFacts: []string{"The reeve is skimming."}},
		Protocol: engine.Protocol{Phase: engine.PhaseAwaitingActer},
	}
	for turn := 1; turn <= 7; turn++ {
		st.Public.History = append(st.Public.History, engine.Entry{
			Turn: turn, Situation: "s" + string(rune('0'+turn)), Choice: "A", Band: engine.BandMixed,
		})
	}
	got, err := g.BuildTurnContext(gameCtx(storeWith(t, st)), pluginapi.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"<game_state>",
		"Turn 8 — Deep Winter",
		"Role: Margrave",
		"Resources: Treasury 41, unrest 20",
		"Ratings: Guile 4, standing 5",
		"Running pressures:",
		"  - The creditors call in (id debt), 3 turns left",
		"Current situation: The Reeve's Books (id tithe)",
		"Options on the table: A = Audit quietly; B = Hang the reeve",
		"Recent decisions:",
		"  turn 3: chose A in s3 → mixed",
		"  turn 4: chose A in s4 → mixed",
		"  turn 5: chose A in s5 → mixed",
		"  turn 6: chose A in s6 → mixed",
		"  turn 7: chose A in s7 → mixed",
		"Director-only (never reveal directly):",
		"  - The reeve is skimming.",
		"State version 8 — pass this as expected_state_version.",
		"</game_state>",
	}, "\n")
	if got != want {
		t.Errorf("turn context:\n%s\nwant:\n%s", got, want)
	}

	bare := engine.State{Meta: engine.Meta{SchemaVersion: 1, StateVersion: 1, Turn: 1}, Public: engine.Public{Role: "Regent"}}
	got, err = g.BuildTurnContext(gameCtx(storeWith(t, bare)), pluginapi.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	want = "<game_state>\nTurn 1\nRole: Regent\nState version 1 — pass this as expected_state_version.\n</game_state>"
	if got != want {
		t.Errorf("bare context = %q, want %q", got, want)
	}
}

func TestGameMaster_DisplayDropsAnUnterminatedBlock(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")
	got := g.TransformForDisplay("The gates hold.\n\n" + gameOpenTag + `{"turn":3,"stats":[`)
	if got != "The gates hold." {
		t.Errorf("got %q", got)
	}
	got = g.TransformForDisplay("a\n" + gameOpenTag + "{}" + gameCloseTag + "\nb" + gameOpenTag + "{}" + gameCloseTag + "\n")
	if got != "a\n\nb" {
		t.Errorf("two blocks: got %q", got)
	}
}

func TestGameMaster_RenderEdgeCases(t *testing.T) {
	t.Parallel()
	g := newGameForTest(t, "")
	render := func(text, role string) []pluginapi.ContentPart {
		return g.RenderContent([]pluginapi.ContentPart{pluginapi.NewTextPart(text)}, role)
	}

	unterminated := "Prose " + gameOpenTag + `{"turn":1`
	if parts := render(unterminated, "assistant"); len(parts) != 1 || parts[0].Text != unterminated {
		t.Errorf("an unterminated block must survive as text, got %+v", parts)
	}

	withBlock := "Prose\n\n" + gameOpenTag + `{"turn":4,"stats":[{"label":"Treasury","value":12}],"show_odds":true}` + gameCloseTag + "\n\nPostscript."
	if parts := render(withBlock, "user"); len(parts) != 1 || parts[0].Text != withBlock {
		t.Errorf("only assistant turns are rendered, got %+v", parts)
	}

	parts := render(withBlock, "assistant")
	if len(parts) != 4 {
		t.Fatalf("got %d parts: %+v", len(parts), parts)
	}
	if parts[0].Text != "Prose" || parts[1].Text != "**Turn 4**" || parts[3].Text != "Postscript." {
		t.Errorf("text parts = %q / %q / %q", parts[0].Text, parts[1].Text, parts[3].Text)
	}
	if parts[2].Fragment == nil || string(parts[2].Fragment.Props) != `{"pairs":[{"key":"Treasury","value":"12"}]}` {
		t.Errorf("status panel = %+v", parts[2].Fragment)
	}

	// A block with nothing to show still must not delete the surrounding prose.
	parts = render("Before"+gameOpenTag+`{"turn":1,"stats":null,"show_odds":false}`+gameCloseTag, "assistant")
	if len(parts) != 1 || parts[0].Text != "Before" {
		t.Errorf("empty block: %+v", parts)
	}
}

func TestGameMaster_InitializeOverAnUninitializedSnapshot(t *testing.T) {
	t.Parallel()
	blank := engine.State{
		Meta:     engine.Meta{SchemaVersion: engine.SchemaVersion},
		Protocol: engine.Protocol{Phase: engine.PhaseUninitialized},
	}
	g := newGameForTest(t, "")
	_, err := g.ExecuteTool(gameCtx(storeWith(t, blank)), "game_commit_turn", json.RawMessage(`{"kind":"resolve","choice_id":"A"}`))
	if err == nil || !strings.Contains(err.Error(), "no campaign yet") {
		t.Errorf("resolve on an uninitialized snapshot: got %v", err)
	}
	out := commit(t, g, storeWith(t, blank), quietInit("", survivable))
	if out["committed"] != true || out["turn"] != float64(1) {
		t.Errorf("initialize over an uninitialized snapshot: %v", out)
	}
}

var _ host.PluginStateStore = (*stubStateStore)(nil)

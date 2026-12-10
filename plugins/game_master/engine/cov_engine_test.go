package engine

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateScenario_RejectsEachMalformedShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mutate  func(*Scenario)
		wantErr string
	}{
		{"blank role", func(s *Scenario) { s.Role = "  " }, "role is required"},
		{"no resources", func(s *Scenario) { s.Resources = nil }, "at least one resource"},
		{"no ratings", func(s *Scenario) { s.Ratings = nil }, "at least one rating"},
		{"stat without id", func(s *Scenario) { s.Resources[0].ID = " " }, "stat is missing an id"},
		{"duplicate id across groups", func(s *Scenario) { s.Ratings[0].ID = "treasury" }, `duplicate stat id "treasury"`},
		{"max equals min", func(s *Scenario) { s.Resources[0].Min, s.Resources[0].Max, s.Resources[0].Start = 5, 5, 5 }, `stat "treasury" has max <= min`},
		{"start below min", func(s *Scenario) { s.Resources[0].Start = -1 }, `stat "treasury" starts outside its own bounds`},
		{"start above max", func(s *Scenario) { s.Ratings[0].Start = 11 }, `stat "guile" starts outside its own bounds`},
		{"loss on unknown stat", func(s *Scenario) { s.LossWhen[0].Stat = "morale" }, `condition references unknown stat "morale"`},
		{"victory on unknown stat", func(s *Scenario) {
			s.VictoryWhen = []Condition{{Stat: "glory", Op: ">=", Value: 1}}
		}, `condition references unknown stat "glory"`},
		{"bad operator", func(s *Scenario) { s.LossWhen[0].Op = "==" }, `condition op must be <= or >=, got "=="`},
		{"opening without id", func(s *Scenario) { s.OpeningScene.ID = "" }, "situation: id is required"},
		{"choice without id", func(s *Scenario) { s.OpeningScene.Choices[1].ID = " " }, `situation "granary": a choice is missing an id`},
		{"duplicate choice id", func(s *Scenario) { s.OpeningScene.Choices[1].ID = "A" }, `duplicate choice id "A"`},
		{"choice without label", func(s *Scenario) { s.OpeningScene.Choices[0].Label = "" }, `choice "A": label is required`},
		{"rating is a resource", func(s *Scenario) { s.OpeningScene.Choices[0].Rating = "treasury" }, `rating "treasury" is not a declared rating`},
		{"unknown stakes", func(s *Scenario) { s.OpeningScene.Choices[0].Stakes = "ruinous" }, `unknown stakes "ruinous" (want one of [minor standard major])`},
		{"advances unknown stat", func(s *Scenario) { s.OpeningScene.Choices[0].Advances = "glory" }, `advances unknown stat "glory"`},
		{"costs unknown stat", func(s *Scenario) { s.OpeningScene.Choices[1].Costs = "blood" }, `choice "B": costs unknown stat "blood"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sc := demoScenario()
			tc.mutate(&sc)
			err := ValidateScenario(sc)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateScenario: got %v, want it to contain %q", err, tc.wantErr)
			}
			if _, err := Initialize(sc, 1); err == nil {
				t.Error("Initialize must refuse what ValidateScenario refuses")
			}
		})
	}
}

func TestPriceSituation_RejectsUndeclaredStats(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	d := demoScenario().OpeningScene
	d.Choices[0].Costs = "blood"
	if _, err := PriceSituation(st, d); err == nil || !strings.Contains(err.Error(), `costs unknown stat "blood"`) {
		t.Errorf("got %v", err)
	}
}

func TestResolve_NeedsAnActiveSituation(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	st.Public.Situation = nil
	_, got, err := Resolve(st, "A")
	if err == nil || !strings.Contains(err.Error(), "no active situation") {
		t.Fatalf("got %v", err)
	}
	if got.Meta.Turn != st.Meta.Turn || got.Meta.StateVersion != st.Meta.StateVersion {
		t.Error("a refused resolve must hand the state back unchanged")
	}
}

func TestResolve_VictoryConditionEndsTheCampaign(t *testing.T) {
	t.Parallel()
	sc := demoScenario()
	sc.VictoryWhen = []Condition{{Stat: "standing", Op: ">=", Value: 0, Label: "The march holds"}}
	st, err := Initialize(sc, 42)
	if err != nil {
		t.Fatal(err)
	}
	tr, next, err := Resolve(st, "a") // ids match case-insensitively
	if err != nil {
		t.Fatal(err)
	}
	want := Outcome{Victory: true, Label: "The march holds", Turn: 2}
	if tr.Outcome == nil || *tr.Outcome != want {
		t.Fatalf("transition outcome = %+v, want %+v", tr.Outcome, want)
	}
	if next.Public.Outcome == nil || *next.Public.Outcome != want {
		t.Errorf("state outcome = %+v", next.Public.Outcome)
	}
	if next.Protocol.Phase != PhaseFinished || next.Protocol.AllowedCommitKind != "" {
		t.Errorf("protocol = %+v", next.Protocol)
	}
	if len(next.Public.History) != 1 || next.Public.History[0].Choice != "A" {
		t.Errorf("history should record the canonical choice id, got %+v", next.Public.History)
	}
}

func TestConditionMet(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	for _, tc := range []struct {
		c    Condition
		want bool
	}{
		{Condition{Stat: "treasury", Op: "<=", Value: 60}, true},
		{Condition{Stat: "treasury", Op: "<=", Value: 59}, false},
		{Condition{Stat: "guile", Op: ">=", Value: 4}, true},
		{Condition{Stat: "guile", Op: ">=", Value: 5}, false},
		{Condition{Stat: "missing", Op: "<=", Value: 1000}, false},
		{Condition{Stat: "treasury", Op: "!=", Value: 0}, false},
	} {
		if got := conditionMet(st, tc.c); got != tc.want {
			t.Errorf("conditionMet(%+v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}

func TestApplyDeltas_ClampsOnlyWhereALimitIsDeclared(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	delete(st.Public.Limits, "unrest")
	st.applyDeltas(map[string]int{"treasury": 500, "unrest": -70, "guile": -9, "ghost": 3})
	if got := st.Public.Resources["treasury"]; got != 200 {
		t.Errorf("treasury = %d, want clamped to 200", got)
	}
	if got := st.Public.Resources["unrest"]; got != -50 {
		t.Errorf("unrest = %d, want -50 (no declared limit)", got)
	}
	if got := st.Public.Ratings["guile"]; got != 0 {
		t.Errorf("guile = %d, want clamped to 0", got)
	}
	if _, ok := st.Public.StatValue("ghost"); ok {
		t.Error("a delta on an undeclared stat must not create it")
	}
}

func TestRoundHalfUp(t *testing.T) {
	t.Parallel()
	for in, want := range map[float64]int{
		0: 0, 2.4: 2, 2.5: 3, 2.8: 3, -2.4: -2, -2.5: -3, -4.2: -4, -9: -9,
	} {
		if got := roundHalfUp(in); got != want {
			t.Errorf("roundHalfUp(%v) = %d, want %d", in, got, want)
		}
	}
}

func TestPriceImprovised(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	draft := ChoiceDraft{ID: "model-picked", Label: "Marry into the duchy", Rating: "standing",
		Difficulty: "hard", Stakes: "major", Advances: "treasury", Costs: "standing"}

	got, err := PriceImprovised(st, draft)
	if err != nil {
		t.Fatal(err)
	}
	want := Choice{ID: ImprovisedChoiceID, Label: "Marry into the duchy", Rating: "standing",
		Difficulty: "hard", Target: 14, Modifier: 5, Odds: OddsFor(5, 14),
		Stakes: "major", Advances: "treasury", Costs: "standing"}
	if got != want {
		t.Errorf("priced = %+v, want %+v", got, want)
	}
	// Same tags on the menu must price identically: no softer path for free text.
	listed, _ := st.ChoiceByID("B")
	if got.Target != listed.Target || got.Odds != listed.Odds {
		t.Errorf("improvised %+v priced differently from listed %+v", got, listed)
	}

	bad := draft
	bad.Rating = "treasury"
	if _, err := PriceImprovised(st, bad); err == nil || !strings.Contains(err.Error(), "not a declared rating") {
		t.Errorf("bad rating: got %v", err)
	}
	bad = draft
	bad.Difficulty = "effortless"
	if _, err := PriceImprovised(st, bad); err == nil || !strings.Contains(err.Error(), "unknown difficulty") {
		t.Errorf("bad difficulty: got %v", err)
	}

	st.Public.Situation = nil
	if _, err := PriceImprovised(st, draft); err == nil || !strings.Contains(err.Error(), "no active situation") {
		t.Errorf("no situation: got %v", err)
	}
}

func TestAttachImprovised_ReturnsACopy(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	draft := ChoiceDraft{Label: "Bribe the guild", Rating: "guile", Difficulty: "easy",
		Stakes: "minor", Advances: "standing", Costs: "treasury"}

	out, err := AttachImprovised(st, draft)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(out.Protocol.LegalChoiceIDs, ","); got != "A,B,"+ImprovisedChoiceID {
		t.Errorf("legal ids = %q", got)
	}
	c, ok := out.ChoiceByID(ImprovisedChoiceID)
	if !ok || c.Label != "Bribe the guild" || c.Target != 8 {
		t.Errorf("spliced choice = %+v ok=%v", c, ok)
	}
	if len(st.Public.Situation.Choices) != 2 || len(st.Protocol.LegalChoiceIDs) != 2 {
		t.Error("the caller's state must be untouched")
	}
	if _, ok := st.ChoiceByID(ImprovisedChoiceID); ok {
		t.Error("the improvised choice leaked into the caller's situation")
	}

	tr, next, err := Resolve(out, ImprovisedChoiceID)
	if err != nil {
		t.Fatalf("an attached action must resolve like a listed one: %v", err)
	}
	if next.Public.History[0].Choice != ImprovisedChoiceID || tr.Roll.Target != 8 || tr.Roll.Modifier != 4 {
		t.Errorf("resolved %+v / %+v", tr.Roll, next.Public.History[0])
	}

	draft.Stakes = "ruinous"
	if _, err := AttachImprovised(st, draft); err == nil || !strings.Contains(err.Error(), "unknown stakes") {
		t.Errorf("bad stakes: got %v", err)
	}
}

func TestPublic_Accessors(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	p := st.Public

	if got := p.Label("treasury"); got != "Treasury" {
		t.Errorf("Label(treasury) = %q", got)
	}
	p.Labels["unrest"] = ""
	if got := p.Label("unrest"); got != "unrest" {
		t.Errorf("an empty label falls back to the id, got %q", got)
	}
	if got := p.Label("nope"); got != "nope" {
		t.Errorf("an unknown stat falls back to the id, got %q", got)
	}

	if v, ok := p.StatValue("treasury"); !ok || v != 60 {
		t.Errorf("StatValue(treasury) = %d,%v", v, ok)
	}
	if v, ok := p.StatValue("standing"); !ok || v != 5 {
		t.Errorf("StatValue(standing) = %d,%v", v, ok)
	}
	if v, ok := p.StatValue("nope"); ok || v != 0 {
		t.Errorf("StatValue(nope) = %d,%v", v, ok)
	}

	resources, ratings := p.SortedStats()
	if !reflect.DeepEqual(resources, []string{"treasury", "unrest"}) || !reflect.DeepEqual(ratings, []string{"guile", "standing"}) {
		t.Errorf("SortedStats = %v, %v", resources, ratings)
	}

	if c, ok := st.ChoiceByID("b"); !ok || c.ID != "B" {
		t.Errorf("ChoiceByID is case-insensitive, got %+v %v", c, ok)
	}
	if _, ok := st.ChoiceByID("C"); ok {
		t.Error("unknown choice id must not match")
	}
	st.Public.Situation = nil
	if _, ok := st.ChoiceByID("A"); ok {
		t.Error("no situation means no choices")
	}
}

func TestState_Validate(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	if err := st.Validate(); err != nil {
		t.Errorf("a freshly initialized state must validate: %v", err)
	}
	for _, phase := range []Phase{PhaseUninitialized, PhaseFinished} {
		ok := st
		ok.Protocol.Phase = phase
		if err := ok.Validate(); err != nil {
			t.Errorf("phase %q: %v", phase, err)
		}
	}

	bad := st
	bad.Meta.SchemaVersion = 0
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "missing schema_version") {
		t.Errorf("zero schema: got %v", err)
	}
	bad = st
	bad.Meta.SchemaVersion = SchemaVersion + 1
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "newer than this build understands") {
		t.Errorf("future schema: got %v", err)
	}
	bad = st
	bad.Protocol.Phase = "paused"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), `unknown phase "paused"`) {
		t.Errorf("unknown phase: got %v", err)
	}
}

func TestPriceClock_RequiresAnID(t *testing.T) {
	t.Parallel()
	_, err := PriceClock(ClockDraft{ID: " ", Label: "Famine", Length: "short", Weight: "minor",
		Drains: "treasury", Strikes: "treasury"}, demoStats())
	if err == nil || !strings.Contains(err.Error(), "clock: id is required") {
		t.Errorf("got %v", err)
	}
	_, err = PriceClock(ClockDraft{ID: "famine", Label: "", Length: "short", Weight: "minor",
		Drains: "treasury", Strikes: "treasury"}, demoStats())
	if err == nil || !strings.Contains(err.Error(), `clock "famine": label is required`) {
		t.Errorf("got %v", err)
	}
}

func TestTickClocks_DropsDeltasThatCancelOut(t *testing.T) {
	t.Parallel()
	remaining, deltas, events := TickClocks([]Clock{
		{ID: "tax", Label: "Tax season", Remaining: 3, Drain: map[string]int{"treasury": 2, "unrest": 1}},
		{ID: "siege", Label: "The siege", Remaining: 3, Drain: map[string]int{"treasury": -2}},
	})
	if len(remaining) != 2 || remaining[0].Remaining != 2 || remaining[1].Remaining != 2 {
		t.Errorf("remaining = %+v", remaining)
	}
	if !reflect.DeepEqual(deltas, map[string]int{"unrest": 1}) {
		t.Errorf("deltas = %v, want the zero-sum treasury entry dropped", deltas)
	}
	if len(events) != 0 {
		t.Errorf("events = %v", events)
	}
}

func TestClockByID(t *testing.T) {
	t.Parallel()
	st := mustInit(t)
	st.Public.Clocks = []Clock{{ID: "debt", Label: "The creditors", Remaining: 2}}
	if c, ok := st.ClockByID("DEBT"); !ok || c.Label != "The creditors" {
		t.Errorf("ClockByID is case-insensitive, got %+v %v", c, ok)
	}
	if c, ok := st.ClockByID("famine"); ok || c.ID != "" {
		t.Errorf("unknown clock: got %+v %v", c, ok)
	}
}

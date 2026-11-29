package web

import "github.com/jdpedrie/psmith/server/costforecast"

// Board fixtures for the context meter and the cost warning: the header
// ring, the composer's label, General's Cost warning group, the model
// page's row and the inspector's read-only row.

// fxExpired is the boards' label: a 150,000-token prompt written to the
// cache again at $6.25 per million, against a $0.50 level.
func fxExpired() costLabelVM {
	return costLabelVM{Refresh: "/c/c-scroll/partials/cost", Show: true, Now: costTextVM{
		Full: "Cache expired · about $0.94", Short: "about $0.94",
		Title: "150,000 input tokens at $6.25 per million (cache write). Warning level $0.50.",
		Aria:  "Cache expired, about $0.94 to send"}}
}

func fxGauge(tokens, warn int64) gaugeVM {
	g := gaugeVM{Tokens: tokens, Window: 200000, Warn: warn, Label: abbrevTokens(int32(tokens))}
	g.Percent, g.WarnPct = float64(tokens)*100/200000, float64(warn)*100/200000
	g.Fill, g.Ring = contextMeter(tokens, warn)
	return g
}

// boardCostMeterMain is board CostMeterMain: 93k against a 100k warning,
// the ring and the count orange, a reply streaming.
func boardCostMeterMain() convVM {
	c := boardConv()
	c.Gauge = fxGauge(93000, 100000)
	return c
}

// boardCostLabelMain is board CostLabelMain: past the warning level, idle,
// with the label beside Send.
func boardCostLabelMain() convVM {
	c := fxConv(fxUser("u1", "Why does the transcript jump when a long reply finishes?"), fxFirstReply())
	c.Gauge = fxGauge(150000, 100000)
	c.Draft = "Then compare it with paging by date"
	c.Cost = fxExpired()
	return c
}

// boardCostMeterPhone is board CostMeterPhone.
func boardCostMeterPhone() convVM {
	c := boardPhone()
	c.Gauge = fxGauge(93000, 100000)
	return c
}

// boardCostLabelPhone is board CostLabelPhone: the amount alone.
func boardCostLabelPhone() convVM {
	c := boardPhone()
	c.RunID, c.Live = "", liveInit{}
	c.Gauge = fxGauge(150000, 200000)
	c.Draft = "Compare it with paging by date"
	c.Cost = fxExpired()
	return c
}

func saBoardCostShare() generalVM {
	return saBoardGeneral(false)
}

func saBoardCostFixed() generalVM {
	g := saBoardGeneral(false)
	g.Cost = costGroupOf(costforecast.ThresholdSettings{Mode: costforecast.ModeFixed, SharePercent: 10, FixedUSD: 0.5})
	return g
}

// saBoardCostModelGlobal is board CostModelGlobal: a $5 model following the
// global 10%.
func saBoardCostModelGlobal() modelPageVM {
	m := saBoardModel()
	m.In, m.OutP, m.CR, m.CW = "5.00", "25.00", "0.50", "6.25"
	m.Effort, m.EffortPrev, m.Dirty = "", "", 0
	m.Cost = modelCostVM{Global: "$0.50", Source: "10% of input price", Was: "Use global ($0.50)"}
	return m
}

// saBoardCostModelCustom is board CostModelCustom: a $1 model given its own
// $0.05, not yet saved.
func saBoardCostModelCustom() modelPageVM {
	m := saBoardCostModelGlobal()
	m.In, m.OutP, m.CR, m.CW = "1.00", "5.00", "0.10", "1.25"
	m.Cost = modelCostVM{Custom: true, Amount: "$0.05", Global: "$0.10", Source: "10% of input price", Was: "Use global ($0.10)", Changed: true}
	m.Dirty = 1
	return m
}

// boardCostConversation is board CostConversation: the Settings tab with the
// read-only Cost warning row under the call settings.
func boardCostConversation() convVM {
	c := boardInspSettings()
	c.Inspector.Settings.Cost = &costRowVM{Figure: "$0.50", Source: "10% of input price", ModelURL: "/settings/providers/anthropic/models/claude-opus-4-7"}
	return c
}

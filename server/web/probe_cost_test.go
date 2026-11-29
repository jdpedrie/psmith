package web

import (
	"testing"

	"github.com/a-h/templ"
)

func TestProbeCost(t *testing.T) {
	scr := func(c func() convVM) func() templ.Component {
		return func() templ.Component { return conversationScreen(boardList(), c()) }
	}
	nav := boardSettingsNav
	probeAll(t, []probeCase{
		{"CostMeterMain", scr(boardCostMeterMain)},
		{"CostMeterPhone", scr(boardCostMeterPhone)},
		{"CostLabelMain", scr(boardCostLabelMain)},
		{"CostLabelPhone", scr(boardCostLabelPhone)},
		{"CostSettingsShare", func() templ.Component { return generalScreen(nav("general"), saBoardCostShare()) }},
		{"CostSettingsFixed", func() templ.Component { return generalScreen(nav("general"), saBoardCostFixed()) }},
		{"CostModelGlobal", func() templ.Component { return modelScreen(nav("providers"), saBoardCostModelGlobal()) }},
		{"CostModelCustom", func() templ.Component { return modelScreen(nav("providers"), saBoardCostModelCustom()) }},
		{"CostConversation", scr(boardCostConversation)},
	}, nil)
}

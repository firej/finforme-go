package reports

import (
	"fmt"
	"sort"
	"strconv"

	"github.com/evbogdanov/finforme/internal/amount"
)

const (
	cashFlowBandHeight = 104
	cashFlowLabelGap   = 42
	cashFlowPadding    = 23
	cashFlowCategories = 4
)

type cashFlowNode struct {
	value                   amount.Value
	Name, URL, Kind, Amount string
	Cents                   int64
	Color                   int
	LabelY, Top, Height     float64
	Ribbon                  string
}

type cashFlowChart struct {
	Sources, Uses []cashFlowNode
	Height        int
	CenterTop     float64
	CenterHeight  int
	Balanced      bool
}

func BuildCashFlowChart(incomes, expenses []MonthCategory) cashFlowChart {
	var sources, uses []cashFlowNode
	for _, income := range incomes {
		v := income.value()
		switch {
		case v.Sign() > 0:
			sources = append(sources, cashFlowNode{Name: income.Name, URL: income.URL, Kind: "income", value: v})
		case v.Sign() < 0:
			uses = append(uses, cashFlowNode{Name: "Возврат дохода: " + income.Name, URL: income.URL, Kind: "refund", value: v.Neg()})
		}
	}
	color := 0
	for _, expense := range expenses {
		v := expense.value()
		switch {
		case v.Sign() > 0:
			uses = append(uses, cashFlowNode{Name: expense.Name, URL: expense.URL, Kind: "expense", value: v, Color: color % 5})
			color++
		case v.Sign() < 0:
			sources = append(sources, cashFlowNode{Name: "Возврат: " + expense.Name, URL: expense.URL, Kind: "refund", value: v.Neg()})
		}
	}
	if len(sources) == 0 && len(uses) == 0 {
		return cashFlowChart{}
	}

	sources, incoming := groupCashFlowNodes(sources, "Прочие поступления", "income")
	uses, outgoing := groupCashFlowNodes(uses, "Прочие выбытия", "other")
	if incoming.Cmp(outgoing) > 0 {
		uses = append(uses, cashFlowNode{Name: "Осталось", Kind: "surplus", value: incoming.Sub(outgoing)})
	} else if outgoing.Cmp(incoming) > 0 {
		sources = append(sources, cashFlowNode{Name: "Дефицит", Kind: "deficit", value: outgoing.Sub(incoming)})
	}

	height := 2*cashFlowPadding + cashFlowBandHeight + (max(len(sources), len(uses))-1)*cashFlowLabelGap
	centerTop := float64(height-cashFlowBandHeight) / 2
	total := incoming
	if outgoing.Cmp(total) > 0 {
		total = outgoing
	}
	layoutCashFlowNodes(sources, total, centerTop)
	layoutCashFlowNodes(uses, total, centerTop)
	return cashFlowChart{Sources: sources, Uses: uses, Height: height, CenterTop: centerTop, CenterHeight: cashFlowBandHeight, Balanced: incoming.Cmp(outgoing) == 0}
}

func groupCashFlowNodes(nodes []cashFlowNode, otherName, otherKind string) ([]cashFlowNode, amount.Value) {
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].value.Cmp(nodes[j].value) > 0 })
	var total amount.Value
	for _, node := range nodes {
		total = total.Add(node.value)
	}
	if len(nodes) <= cashFlowCategories+1 {
		return nodes, total
	}
	var other amount.Value
	for _, node := range nodes[cashFlowCategories:] {
		other = other.Add(node.value)
	}
	return append(nodes[:cashFlowCategories], cashFlowNode{Name: otherName, Kind: otherKind, value: other}), total
}

func layoutCashFlowNodes(nodes []cashFlowNode, total amount.Value, centerTop float64) {
	outerY := centerTop - float64((len(nodes)-1)*cashFlowLabelGap)/2
	centerY := centerTop
	for i := range nodes {
		node := &nodes[i]
		node.Amount = money(node.value)
		node.Cents, _ = strconv.ParseInt(toCents(node.value).Rat().FloatString(0), 10, 64)
		node.Top = outerY
		node.Height = cashFlowBandHeight * node.value.Float64() / total.Float64()
		node.LabelY = outerY + node.Height/2
		outerBottom, centerBottom := outerY+node.Height, centerY+node.Height
		node.Ribbon = fmt.Sprintf("M3 %.3f C25 %.3f 27 %.3f 49 %.3f V%.3f C27 %.3f 25 %.3f 3 %.3f Z",
			outerY, outerY, centerY, centerY, centerBottom, centerBottom, outerBottom, outerBottom)
		outerY = outerBottom + cashFlowLabelGap
		centerY = centerBottom
	}
}

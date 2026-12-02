package cost

// PlanLine is the cost change of one resource in a plan.
type PlanLine struct {
	// Resource is "service:<name>" or "addon:<name>", as in the plan.
	Resource string   `json:"resource"`
	Before   Estimate `json:"before"`
	After    Estimate `json:"after"`
	// Delta is "+€6.40/mo" (or the change in resource units without rates).
	Delta string `json:"delta"`
}

// Plan is the cost side of a plan: per changed resource and in total.
type Plan struct {
	Lines  []PlanLine `json:"lines"`
	Before Estimate   `json:"before"`
	After  Estimate   `json:"after"`
	Delta  string     `json:"delta,omitempty"`
	Note   string     `json:"note"`
}

// PlanNote says what the figures are.
const PlanNote = "Estimate per month for production from reserved CPU, memory and disk. Other environments add their own share; a sleeping service costs less."

// Change is one resource's usage before and after a plan.
type Change struct {
	Resource      string
	Before, After Usage
}

// Plan prices changes; resources whose usage doesn't change are left out
// of the lines but count in the totals.
func (r Rates) Plan(changes []Change) *Plan {
	p := &Plan{Lines: []PlanLine{}, Note: PlanNote}
	var before, after Usage
	for _, c := range changes {
		before, after = before.Add(c.Before), after.Add(c.After)
		d := r.Delta(c.Before, c.After)
		if d == "" {
			continue
		}
		p.Lines = append(p.Lines, PlanLine{Resource: c.Resource, Before: r.Estimate(c.Before), After: r.Estimate(c.After), Delta: d})
	}
	p.Before, p.After, p.Delta = r.Estimate(before), r.Estimate(after), r.Delta(before, after)
	return p
}

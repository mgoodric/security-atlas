package freshness

// Counts tallies a List result: how many active control versions there are and
// how many of them are fresh. The population and the rule for a version with no
// read-model row are ListEvidenceFreshness's, so the dashboard, the metric
// evaluators and the board brief agree (#3360). total is 0 until the read model
// has a row.
func Counts(rows []ControlFreshness) (total, fresh int) {
	for _, r := range rows {
		if !r.IsStale {
			fresh++
		}
	}
	return len(rows), fresh
}

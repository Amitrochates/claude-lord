package query

// WantsDone reports whether the query asks for sessions marked done, which a
// caller's default view normally hides (see WantsArchived for the same
// reasoning). Without it, typing state:done into a list that pre-filters done
// sessions away would visibly match nothing.
func (q Query) WantsDone() bool {
	for _, t := range q.terms {
		if !t.neg && ((t.key == "state" || t.key == "is") && t.val == "done") {
			return true
		}
	}
	return false
}

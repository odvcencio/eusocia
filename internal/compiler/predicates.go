package compiler

// Standard predicates lower into ordinary comparisons in the shared IR.
var predicates = map[string]predicate{
	// Evidence 981d083d2e905ff5588ddb1ab77baf648b90f758315cc79a688b2a6260f562ba
	"std.has_output": {Match: false, Values: []string{"", "null"}},
}

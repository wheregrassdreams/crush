package common

// WheelScrollLines is the number of content lines one wheel step scrolls.
// The input filter turns terminal wheel samples into raw units carried by
// [CoalescedWheelMsg]; handlers convert those units with [WheelLines], so
// this constant is the single place the step size is defined.
const WheelScrollLines = 2

// WheelLines converts a coalesced wheel delta into a signed line count.
//
// The delta is a sum of raw terminal wheel units, not lines: one unit is one
// physical wheel tick as reported by the terminal. Scaling happens after
// coalescing, so a multi-unit event still scrolls proportionally instead of
// collapsing into one step. A terminal that reports three units per tick
// therefore scrolls [WheelScrollLines] * 3 lines per tick; do not special-case
// terminal identities, since there is no reliable way to tell them apart.
func WheelLines(deltaY float64) int {
	return int(deltaY * WheelScrollLines)
}

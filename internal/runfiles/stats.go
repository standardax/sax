package runfiles

// Proportion is a count out of a total, with its Wilson 95% interval.
type Proportion struct {
	K      int     `json:"k"`                 // the count
	N      int     `json:"n"`                 // out of
	Rate   float64 `json:"rate"`              // k/n; 0 when n is 0
	Lo     float64 `json:"lo"`                // the Wilson 95% interval's lower bound
	Hi     float64 `json:"hi"`                // and its upper bound
	TooFew bool    `json:"too_few,omitempty"` // n under 5: too few runs to say
}

// NumStats summarizes numbers.
type NumStats struct {
	N      int     `json:"n"`      // how many numbers
	Mean   float64 `json:"mean"`   // their mean
	Median float64 `json:"median"` // their median (the upper middle one for an even count)
	Min    float64 `json:"min"`    // the smallest
	Max    float64 `json:"max"`    // the largest
}

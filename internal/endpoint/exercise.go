package endpoint

import (
	"regexp"
	"time"
)

// ExerciseID is an exercise request's id: it names the request's phase ("request:<id>").
// A Go suite's validate and a config's loader both hold an exercise to it and to the bounds below.
var ExerciseID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

// Bounds on an exercise: how long it waits for the app to answer ready, for each request, and to
// settle, and how many requests it sends.
const (
	MaxExerciseReady    = 600 * time.Second
	MaxExerciseRequest  = 300 * time.Second
	MaxExerciseSettle   = 120 * time.Second
	MaxExerciseRequests = 20
)

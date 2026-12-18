//go:build !unix

package configv2

// oNonblock is nothing where there are no FIFOs to wait on.
const oNonblock = 0

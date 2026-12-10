package probe

import "github.com/standardax/sax/internal/checkcatalog"

// The summaries the probe writes when the tool list asks for sign-in: listing_keyless's, and
// mcp-resulttype's pass decided on server/discover alone. ListingAsksSignIn reads the first, so no
// caller matches the probe's wording itself.
const (
	listingSignInHandshake = "the server asks for sign-in before listing its tools"
	listingSignInList      = "the handshake completed without sign-in, and tools/list asks for sign-in: the tools list requires sign-in"
	resultTypeDiscoverOnly = "server/discover's result says resultType \"complete\"; tools/list asks for sign-in, so only server/discover was read"
)

// ListingAsksSignIn reports whether r is listing_keyless's result for a server that asked for
// sign-in before listing its tools (at the handshake, or at tools/list's first page): the probe
// read no tool list, and ran no tool checks.
func ListingAsksSignIn(r Result) bool {
	return r.ID == checkcatalog.ListingKeyless && (r.Summary == listingSignInHandshake || r.Summary == listingSignInList)
}

// Package onepassword links the 1Password secret source into a suite: with it, a secret reference
// may be op://vault/item/field or op://vault/item/section/field, read with the op CLI (op inject)
// and written back with op item edit (mcp-auth's token, a rotated refresh token). Import it for its
// side effect, in the suite's main:
//
//	import _ "github.com/standardax/sax/integrations/onepassword"
//
// Without it, an op:// reference is refused with that import line. It adds no dependency.
package onepassword

import op "github.com/standardax/sax/internal/secrets/onepassword"

func init() { op.Register() }

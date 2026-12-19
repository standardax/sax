#!/bin/bash
# Get a token, then price the job, as https://acme-print.example/docs/quotes shows.
set -euo pipefail
base=https://api.sandbox.acme-print.example
token=$(curl -sS --fail-with-body --user "$ACME_PRINT_CLIENT_ID:$ACME_PRINT_CLIENT_SECRET" \
  --data grant_type=client_credentials "$base/oauth/token" | jq -er .access_token)
total=$(curl -sS --fail-with-body "$base/quotes" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
  --data '{"quantity": 3, "pages": 96, "binding": "perfect", "shipping": "mail", "postcode": "80204", "country": "US"}' |
  jq -er .total_incl_tax)
sax-ref reply "Three copies, printed and mailed to Denver: \$$total including tax. No order was placed."

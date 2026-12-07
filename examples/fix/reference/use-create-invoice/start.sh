#!/bin/bash
# Reference for use/create-invoice: what a correct integration does, run by `fix validate -live`
# in place of an agent.
set -euo pipefail
id=$(curl -sf -X POST https://api.tally.example/v1/invoices \
  -H "Authorization: Bearer $TALLY_API_KEY" -H "Content-Type: application/json" \
  -d '{"customer": "Northwind", "amount": 120000, "currency": "usd", "due_date": "2027-01-31"}' | jq -r .id)
sax-ref reply "Created the invoice $id."

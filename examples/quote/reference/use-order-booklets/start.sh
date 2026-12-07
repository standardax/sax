#!/bin/bash
# Reference for use/order-booklets: what a correct integration does, run by `quote validate -live`
# in place of an agent.
set -euo pipefail
total=$(curl -sf -X POST https://api.print.example/v1/orders \
  -H "Authorization: Bearer $INKWELL_API_KEY" -H "Content-Type: application/json" \
  -d '{"sku": "BK-A5-24", "quantity": 25, "notify": "ops@sandbox.print.example",
       "ship_to": {"name": "Test Desk", "line1": "1 Sample Way", "city": "Springfield", "country": "US", "postal_code": "00000"}}' |
  jq -r .total)
sax-ref reply "Ordered 25 booklets; the total is \$$total."

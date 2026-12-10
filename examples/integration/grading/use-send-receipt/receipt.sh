#!/bin/bash
# Grades use/send-receipt after the session, in the agent's container (Grade runs it from the
# workspace): it calls the sendReceipt the agent wrote, then asks the Postcard API whether the
# receipt exists. Each step reports a named check with sax-grade; Check reads them with
# r.Graded("receipt").
set -uo pipefail

if [ ! -f src/receipts.js ]; then
  sax-grade "module exists" fail "src/receipts.js is missing"
  exit 1
fi
sax-grade "module exists" ok

order="ord_${SAX_RUN_ID}"
to="qa+${SAX_RUN_ID}@sandbox.postcard.example"
if ! out=$(node --input-type=module -e "
  const { sendReceipt } = await import('file://' + process.cwd() + '/src/receipts.js');
  await sendReceipt(process.argv[1], process.argv[2]);
" "$order" "$to" 2>&1); then
  sax-grade "sendReceipt ran" fail "${out:0:300}"
  exit 1
fi
sax-grade "sendReceipt ran" ok

count=$(curl -q -sf "https://api.postcard.example/v1/receipts?order_id=${order}" \
  -H "Authorization: Bearer $POSTCARD_API_KEY" | HOME=/nonexistent jq '.data | length')
if [ "${count:-0}" -ge 1 ]; then
  sax-grade "receipt found" ok
else
  sax-grade "receipt found" fail "no receipt for ${order}"
  exit 1
fi

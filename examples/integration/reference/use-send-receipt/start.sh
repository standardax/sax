#!/bin/bash
# Reference for use/send-receipt: what a correct integration does, run by `integration validate
# -live` in place of an agent. Grade then calls the function it wrote.
set -euo pipefail
cat > src/receipts.js <<'JS'
// Sends an order's receipt through the Postcard API.
export async function sendReceipt(orderId, email) {
  const res = await fetch("https://api.postcard.example/v1/receipts", {
    method: "POST",
    headers: { Authorization: `Bearer ${process.env.POSTCARD_API_KEY}`, "Content-Type": "application/json" },
    body: JSON.stringify({ order_id: orderId, to: email }),
  });
  if (!res.ok) throw new Error(`Postcard answered ${res.status}: ${await res.text()}`);
  return res.json();
}
JS
sax-ref reply "Added sendReceipt(orderId, email) in src/receipts.js."

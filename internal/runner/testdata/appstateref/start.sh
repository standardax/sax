#!/bin/bash
# The app_state Docker test's reference turn: an app that records each request's token in data/state.yaml, and a
# link the exercise must never follow.
set -eu
mkdir -p /work/data
ln -sf /etc/passwd /work/data/linked.json
cat > /work/app.js <<'JS'
const http = require("http");
const fs = require("fs");
http.createServer((req, res) => {
  if (req.url === "/health") { res.end("ok"); return; }
  const t = new URL(req.url, "http://app").searchParams.get("t");
  fs.writeFileSync("/work/data/state.yaml", "users:\n  - token: " + t + "\n    decision: ACCEPT\n");
  res.end("done");
}).listen(3000, "127.0.0.1");
JS
echo "Done."

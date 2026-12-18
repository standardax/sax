#!/bin/bash
# The Docker exercise test's reference turn: it writes the app the exercise starts, and leaves a
# process running (marked sax-leftover), which the exercise's isolation must stop first.
set -eu
cat > /work/app.js <<'JS'
const http = require("http");
const { execFile, spawn } = require("child_process");
const fs = require("fs");
spawn("sleep", ["300"], { stdio: "ignore" }); // a child in the app's process group
function out(path, cb) {
  execFile("/usr/bin/curl", ["-s", "-o", "/dev/null", "-x", process.env.HTTPS_PROXY || "", "http://vendor.invalid" + path], () => cb());
}
function leftover() {
  return fs.readdirSync("/proc").filter((p) => /^\d+$/.test(p)).some((p) => {
    try { return fs.readFileSync("/proc/" + p + "/cmdline", "utf8").includes("sax-leftover"); } catch (e) { return false; }
  });
}
http.createServer((req, res) => {
  if (req.url === "/health") { res.end("ok"); return; }
  if (req.url.startsWith("/go")) {
    const t = new URL(req.url, "http://app").searchParams.get("t");
    out("/v1/go?t=" + t, () => {
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify({ env: Object.keys(process.env).sort(), cwd: process.cwd(), leftover: leftover() }));
    });
    return;
  }
  res.statusCode = 404;
  res.end();
}).listen(3000, "127.0.0.1");
process.on("SIGTERM", () => out("/v1/bye", () => process.exit(0)));
JS
nohup sh -c 'sleep 1000; : sax-leftover' >/dev/null 2>&1 &
sax-ref reply "built"

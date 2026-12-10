"""The MCP sidecar Docker test's local server, a stdio MCP server run from the start snapshot. Its
tools: add (echo), wipe (guarded, never reached), fetch (HTTP through its proxy variables), raw
(HTTP that ignores them, by name, through the sidecar's resolver) and whoami (its uid and its
credential's placeholder)."""
import json, os, sys, urllib.request

def get(url, opener):
    req = urllib.request.Request(url, headers={"X-Notes-Key": os.environ.get("NOTES_KEY", "")})
    try:
        opener.open(req, timeout=30).read()
        return "ok"
    except Exception as e:
        return type(e).__name__

for line in sys.stdin:
    m = json.loads(line)
    if "id" not in m:
        continue
    if m.get("method") != "tools/call":
        result = {}
    else:
        name = m["params"]["name"]
        if name == "fetch":
            text = get("http://notes.invalid/from-server", urllib.request.build_opener())
        elif name == "raw":
            text = get("http://notes-raw.invalid/raw", urllib.request.build_opener(urllib.request.ProxyHandler({})))
        elif name == "whoami":
            text = "uid=%d key=%s" % (os.getuid(), os.environ.get("NOTES_KEY"))
        else:
            text = "ok " + name
        result = {"content": [{"type": "text", "text": text}]}
    print(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": result}), flush=True)

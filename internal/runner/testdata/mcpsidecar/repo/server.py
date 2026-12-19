"""The MCP sidecar Docker test's local server, a stdio MCP server run from the start snapshot. Its
tools: add (echo), wipe (guarded, never reached), fetch (HTTP through its proxy variables), raw
(HTTP that ignores them: by a name that doesn't exist, which the sidecar's resolver, the proxy,
answers NXDOMAIN; then to the address it gives the proxy's own name, as a client that resolved the
name would connect) and whoami (its uid and its credential's placeholder)."""
import json, os, socket, sys, urllib.request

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
            direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            text = get("http://notes-raw.invalid/raw", direct)
            req = urllib.request.Request("http://%s/raw" % socket.gethostbyname("proxy"),
                                         headers={"Host": "notes-raw.invalid", "X-Notes-Key": os.environ.get("NOTES_KEY", "")})
            try:
                direct.open(req, timeout=30).read()
                text += " ok"
            except Exception as e:
                text += " " + type(e).__name__
        elif name == "whoami":
            text = "uid=%d key=%s" % (os.getuid(), os.environ.get("NOTES_KEY"))
        else:
            text = "ok " + name
        result = {"content": [{"type": "text", "text": text}]}
    print(json.dumps({"jsonrpc": "2.0", "id": m["id"], "result": result}), flush=True)

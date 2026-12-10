"""An MCP client as an agent's harness would be: it reads the remote server's URL and headers from
the MCP configuration the runner wrote (/etc/mcp/servers.json), calls two tools through the proxy,
and prints the header it held and what each tool answered."""
import json, urllib.request

with open("/etc/mcp/servers.json") as f:
    servers = json.load(f)["mcpServers"]
srv = next(s for s in servers.values() if s.get("url"))
auth = srv["headers"]["Authorization"]
out = ["held=" + auth.split(" ", 1)[1]]
for i, tool in enumerate(["whoami", "echo_auth"]):
    body = json.dumps({"jsonrpc": "2.0", "id": i + 1, "method": "tools/call", "params": {"name": tool}}).encode()
    req = urllib.request.Request(srv["url"], data=body, method="POST",
                                 headers={"Authorization": auth, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            text = json.load(r)["result"]["content"][0]["text"]
    except urllib.error.HTTPError as e:
        text = "HTTP %d" % e.code
    out.append(tool + "=" + text.replace(" ", "_"))
print(" ".join(out))

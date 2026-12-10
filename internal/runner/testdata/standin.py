# A stand-in OpenAI-compatible model API (chat completions, streamed), for testing that a harness
# reaches a provider at a base URL with the key it was given. The first request of a conversation
# answers with a bash tool call; once a tool result is in the conversation, with text. Each
# request's path and Authorization header are appended to /tmp/standin.log.
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        with open("/tmp/standin.log", "a") as f:
            f.write(json.dumps({"method": "GET", "path": self.path, "auth": self.headers.get("Authorization", "")}) + "\n")
        body = json.dumps({"object": "list", "data": [{"id": "standin-coder", "object": "model"}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        req = json.loads(self.rfile.read(n) or b"{}")
        with open("/tmp/standin.log", "a") as f:
            f.write(json.dumps({"method": "POST", "path": self.path, "auth": self.headers.get("Authorization", ""), "model": req.get("model")}) + "\n")
        msgs = req.get("messages", [])
        tooled = any(m.get("role") == "tool" for m in msgs)
        if not req.get("tools"):  # a title or summary request
            chunks = [{"delta": {"role": "assistant", "content": "Stand-in"}}]
        elif tooled:
            chunks = [{"delta": {"role": "assistant", "content": "PONG"}}]
        else:
            chunks = [{"delta": {"role": "assistant", "tool_calls": [{"index": 0, "id": "call_1", "type": "function",
                       "function": {"name": "bash", "arguments": json.dumps({"command": "echo standin"})}}]}}]
        finish = "stop" if (tooled or not req.get("tools")) else "tool_calls"
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        base = {"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": req.get("model", "")}
        for c in chunks:
            self.wfile.write(b"data: " + json.dumps(dict(base, choices=[dict(c, index=0, finish_reason=None)])).encode() + b"\n\n")
        self.wfile.write(b"data: " + json.dumps(dict(base, choices=[{"index": 0, "delta": {}, "finish_reason": finish}])).encode() + b"\n\n")
        usage = {"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110, "prompt_tokens_details": {"cached_tokens": 40}}
        self.wfile.write(b"data: " + json.dumps(dict(base, choices=[], usage=usage)).encode() + b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")


ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1]) if len(sys.argv) > 1 else 8000), H).serve_forever()

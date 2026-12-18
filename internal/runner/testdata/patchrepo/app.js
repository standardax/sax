const http = require("http");
const answer = "before";
http.createServer((req, res) => {
  if (req.url === "/health") { res.end("ok"); return; }
  res.end(answer);
}).listen(3000, "127.0.0.1");

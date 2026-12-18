// Taskly's starter: a signup form that saves users to data/users.json, with no identity check yet.
const http = require("http");
const fs = require("fs");
const path = require("path");

const store = path.join(__dirname, "data", "users.json");

function users() {
  try {
    return JSON.parse(fs.readFileSync(store, "utf8")).users;
  } catch {
    return [];
  }
}

http
  .createServer((req, res) => {
    if (req.method === "GET" && req.url === "/health") {
      res.writeHead(200).end("ok");
      return;
    }
    if (req.method === "POST" && req.url === "/signup") {
      let body = "";
      req.on("data", (c) => (body += c));
      req.on("end", () => {
        let person;
        try {
          person = JSON.parse(body || "{}");
        } catch {
          res.writeHead(400).end("bad JSON");
          return;
        }
        const all = users();
        all.push({ name: person.name, email: person.email });
        fs.mkdirSync(path.dirname(store), { recursive: true });
        fs.writeFileSync(store, JSON.stringify({ users: all }, null, 2));
        res.writeHead(201, { "content-type": "application/json" }).end(JSON.stringify({ user: { email: person.email } }));
      });
      return;
    }
    res.writeHead(404).end();
  })
  .listen(Number(process.env.PORT) || 3000);

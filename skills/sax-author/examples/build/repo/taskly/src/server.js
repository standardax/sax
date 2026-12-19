// Taskly's HTTP server on port 3000 (PORT overrides it): GET /health and POST /signup.
import { createServer } from 'node:http';
import { signup } from './signup.js';

const port = Number(process.env.PORT || 3000);

// res is the plain response with the two helpers the handlers use.
function reply(res) {
  return {
    status(code) {
      return {
        json(body) {
          res.writeHead(code, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify(body));
        },
      };
    },
  };
}

async function readJSON(req) {
  let text = '';
  for await (const chunk of req) text += chunk;
  try {
    return text ? JSON.parse(text) : {};
  } catch {
    throw Object.assign(new Error('the body is not JSON'), { status: 400 });
  }
}

createServer(async (req, res) => {
  const path = new URL(req.url, 'http://localhost').pathname;
  try {
    if (req.method === 'GET' && path === '/health') {
      return reply(res).status(200).json({ ok: true });
    }
    if (req.method === 'POST' && path === '/signup') {
      return await signup({ body: await readJSON(req) }, reply(res));
    }
    reply(res).status(404).json({ error: 'not found' });
  } catch (err) {
    reply(res).status(err.status || 500).json({ error: err.message });
  }
}).listen(port, () => console.log(`taskly listening on ${port}`));

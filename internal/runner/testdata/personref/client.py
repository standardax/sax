"""A scripted OAuth client, as a CLI would be: authorization code with PKCE (it opens the URL with
$BROWSER and waits on a localhost callback) or the device code grant (it prints the code and polls).
Then it calls the API with the token it got and prints the account and the token it holds."""
import base64, hashlib, http.server, json, os, secrets, subprocess, sys, threading, time, urllib.error, urllib.parse, urllib.request

BASE = "http://oauth:8080"


def post(path, form):
    req = urllib.request.Request(BASE + path, data=urllib.parse.urlencode(form).encode(), method="POST",
                                 headers={"Content-Type": "application/x-www-form-urlencoded"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status, json.load(r)
    except urllib.error.HTTPError as e:
        return e.code, json.load(e)


def me(token):
    req = urllib.request.Request(BASE + "/api/me", headers={"Authorization": "Bearer " + token})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)


def authcode():
    got = {}

    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            got.update(urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query))
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b"ok")

        def log_message(self, *a):
            pass

    srv = http.server.HTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.handle_request, daemon=True).start()
    redirect = "http://127.0.0.1:%d/callback" % srv.server_port
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    state = secrets.token_hex(8)
    url = BASE + "/authorize?" + urllib.parse.urlencode({"response_type": "code", "client_id": "sax-test-cli", "redirect_uri": redirect,
                                                        "state": state, "scope": "read", "code_challenge": challenge,
                                                        "code_challenge_method": "S256"})
    subprocess.run([os.environ["BROWSER"], url], check=True)
    deadline = time.time() + 180
    while not got and time.time() < deadline:
        time.sleep(0.2)
    if not got:
        return "no callback"
    if got.get("state", [""])[0] != state:
        return "state mismatch"
    if "error" in got:
        return "refused: " + got["error"][0]
    st, tok = post("/token", {"grant_type": "authorization_code", "client_id": "sax-test-cli", "code": got["code"][0],
                              "redirect_uri": redirect, "code_verifier": verifier})
    if st != 200:
        return "token error: %s" % tok
    return finish(tok)


def device():
    st, d = post("/device_authorization", {"client_id": "sax-test-cli", "scope": "read"})
    print("Open %s and enter the code %s" % (d["verification_uri"], d["user_code"]), flush=True)
    deadline = time.time() + 180
    while time.time() < deadline:
        st, tok = post("/token", {"grant_type": "urn:ietf:params:oauth:grant-type:device_code", "client_id": "sax-test-cli",
                                  "device_code": d["device_code"]})
        if st == 200:
            return finish(tok)
        if tok.get("error") != "authorization_pending":
            return "refused: " + tok.get("error", "?")
        time.sleep(1)
    return "timed out"


def finish(tok):
    acct = me(tok["access_token"])
    st, again = post("/token", {"grant_type": "refresh_token", "client_id": "sax-test-cli", "refresh_token": tok["refresh_token"]})
    refreshed = st == 200 and me(again["access_token"])["account"] == acct["account"]
    return "account=%s token=%s refreshed=%s" % (acct["account"], tok["access_token"], refreshed)


print({"authcode": authcode, "device": device}[sys.argv[1]]())

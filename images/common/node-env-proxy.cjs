'use strict';
// Loaded into every Node process by NODE_OPTIONS (--require). With NODE_USE_ENV_PROXY=1 (or
// --use-env-proxy), Node routes fetch and the http and https modules' global agents through
// HTTP_PROXY / HTTPS_PROXY (minus NO_PROXY), but an agent a program makes itself
// (new https.Agent({keepAlive: true}), a subclass such as agentkeepalive's, agent: false) connects
// directly, as libraries like node-fetch with agentkeepalive and stripe do. This makes every agent
// take the same proxy settings unless its options set proxyEnv themselves, or it makes its own
// sockets (createSocket: agent-base's proxy agents, https-proxy-agent and the like, route
// themselves, and break if given proxyEnv).
const http = require('http');
const https = require('https');

// Node decides whether the proxy variables apply (NODE_USE_ENV_PROXY, --use-env-proxy); its global
// agent shows the decision.
if (http.globalAgent && http.globalAgent.options && http.globalAgent.options.proxyEnv) {
  const names = ['http_proxy', 'HTTP_PROXY', 'https_proxy', 'HTTPS_PROXY', 'no_proxy', 'NO_PROXY'];
  const withProxyEnv = (options) => {
    if (options != null && (typeof options !== 'object' || Object.prototype.hasOwnProperty.call(options, 'proxyEnv'))) {
      return options;
    }
    const proxyEnv = {};
    for (const n of names) proxyEnv[n] = process.env[n];
    return Object.assign({}, options, { proxyEnv });
  };
  const ownSockets = (agent, Base) => {
    for (let p = Object.getPrototypeOf(agent); p && p !== Base.prototype; p = Object.getPrototypeOf(p)) {
      if (Object.prototype.hasOwnProperty.call(p, 'createSocket')) return true;
    }
    return false;
  };
  for (const mod of [http, https]) {
    const Base = mod.Agent;
    // A function, not a class, so old-style subclasses (Agent.call(this, options)) still work. It
    // shares Base's prototype: instanceof holds both ways, for Node's own agents too.
    const Agent = function Agent(options) {
      if (!(this instanceof Base)) return new Agent(options);
      Base.call(this, ownSockets(this, Base) ? options : withProxyEnv(options));
    };
    Agent.prototype = Base.prototype;
    Object.setPrototypeOf(Agent, Base);
    for (const k of Object.getOwnPropertyNames(Base)) {
      if (['length', 'name', 'prototype', 'arguments', 'caller'].includes(k)) continue;
      Object.defineProperty(Agent, k, {
        configurable: true,
        enumerable: Object.getOwnPropertyDescriptor(Base, k).enumerable,
        get: () => Base[k],
        set: (v) => { Base[k] = v; },
      });
    }
    // agent: false makes `new defaultAgent.constructor()`.
    Object.defineProperty(Base.prototype, 'constructor', { value: Agent, writable: true, configurable: true });
    mod.Agent = Agent;
  }
  require('module').syncBuiltinESMExports();
}

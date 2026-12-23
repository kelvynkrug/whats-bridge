/**
 * whats-bridge · painel. HTML+CSS+JS vanilla, sem build e sem CDN, SVG à mão.
 *
 * Modo mock: abra com ?mock=1 (dados completos), ?mock=empty, ?mock=error, ?mock=pairing
 * ou ?mock=close para exercitar cada estado sem o daemon. Identidade da instância no mock:
 * &label=Trabalho&color=%23F7B00D; a conta atual no seletor: &port=7791.
 * mock-data.js is not embedded in the binary: serve the web/ folder directly, e.g.
 * `python3 -m http.server -d web 8000` and open http://127.0.0.1:8000/index.html?mock=1.
 * Served by the daemon, ?mock is ignored.
 *
 * Segurança: texto de mensagem é de terceiros. Tudo que vem do daemon entra na página
 * só por textContent (nunca innerHTML).
 */
(function () {
  'use strict';

  var TOKEN_KEY = 'whats-bridge-token';
  // Servido pelo próprio daemon, o painel fala com a origem que o serviu: com mais de uma
  // instância (uma porta por número), cada painel enxerga só o seu daemon.
  var DEFAULT_BASE = /^https?:$/.test(location.protocol) ? location.origin : 'http://127.0.0.1:7790';
  // O daemon tira este agente das métricas: sem isso, o polling do painel era quase todo o "uso".
  var AGENT = 'dashboard';
  var REFRESH_MS = 10000;
  var QR_LIFETIME_MS = 20000;
  var FEED_MAX = 6;

  var qs = new URLSearchParams(location.search);
  var MOCK = qs.has('mock') ? (qs.get('mock') || '1') : null;

  // Strings and locale come from i18n.js, loaded before this file.
  var t = window.WA_I18N.t;
  var tn = window.WA_I18N.tn;
  var LOCALE = window.WA_I18N.locale;

  var WINDOWS = { 3600000: true, 86400000: true, 604800000: true, 2592000000: true };

  /** The range, bucket and comparison texts of the selected time window. */
  function windowText() {
    var w = WINDOWS[state.windowMs] ? state.windowMs : 86400000;
    return { range: t('window.' + w + '.range'), bucket: t('window.' + w + '.bucket'), vs: t('window.' + w + '.vs') };
  }

  var state = {
    windowMs: 86400000,
    paused: false,
    offline: false,
    inFlight: false,
    lastUpdated: null,
    nextRefreshAt: 0,
    callsLimit: 8,
    callsErrorsOnly: false,
    refreshQueued: false,
    auditLimit: 8,
    expandedCalls: {},
    data: {},
    feed: [],
    lastQr: null,
    qrSeenAt: 0,
    eventsCtl: null,
    eventsRetry: null,
    mockFeed: null,
    pendingInstances: null,
    dataAt: 0,
    draftAcks: {},
    draftBusy: {}
  };

  // ---------------------------------------------------------------- utils

  function $(id) { return document.getElementById(id); }

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  }

  var SVGNS = 'http://www.w3.org/2000/svg';
  function svgEl(tag, attrs) {
    var n = document.createElementNS(SVGNS, tag);
    for (var k in attrs) n.setAttribute(k, attrs[k]);
    return n;
  }

  function icon(id, cls) {
    var s = svgEl('svg', { class: 'ic' + (cls ? ' ' + cls : ''), 'aria-hidden': 'true' });
    s.appendChild(svgEl('use', { href: '#' + id }));
    return s;
  }

  function clear(node) { while (node.firstChild) node.removeChild(node.firstChild); }

  function fmtInt(n) { return Number(n || 0).toLocaleString(LOCALE); }

  /** One decimal place, with the decimal separator of the locale. */
  function fmtDec(v) {
    return v.toLocaleString(LOCALE, { minimumFractionDigits: 1, maximumFractionDigits: 1, useGrouping: false });
  }

  function fmtMs(ms) {
    if (ms == null || isNaN(ms)) return '-';
    if (ms < 1000) return Math.round(ms) + 'ms';
    return fmtDec(ms / 1000) + 's';
  }

  function fmtBytes(b) {
    if (!b) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB'];
    var i = Math.min(units.length - 1, Math.floor(Math.log(b) / Math.log(1024)));
    var v = b / Math.pow(1024, i);
    return (v >= 100 || i === 0 ? Math.round(v) : fmtDec(v)) + ' ' + units[i];
  }

  function pct(part, total) {
    if (!total) return '0%';
    var v = part / total * 100;
    return (v >= 10 || v === 0 ? Math.round(v) : fmtDec(v)) + '%';
  }

  function relTime(ts) {
    if (!ts) return '-';
    var s = Math.max(0, Math.floor((Date.now() - ts) / 1000));
    if (s < 10) return t('time.now');
    if (s < 60) return t('time.seconds', { n: s });
    var m = Math.floor(s / 60);
    if (m < 60) return t('time.minutes', { n: m });
    var h = Math.floor(m / 60);
    if (h < 24) return t('time.hours', { n: h });
    return tn('time.days', Math.floor(h / 24));
  }

  function fmtClock(ts) {
    return new Date(ts).toLocaleTimeString(LOCALE, { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  }

  function fmtDayTime(ts) {
    if (!ts) return '-';
    return new Date(ts).toLocaleString(LOCALE, { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
  }

  function fmtUptime(since) {
    var m = Math.max(0, Math.floor((Date.now() - since) / 60000));
    if (m < 60) return m + ' min';
    var h = Math.floor(m / 60);
    if (h < 48) return h + 'h' + String(m % 60).padStart(2, '0');
    return tn('days', Math.floor(h / 24));
  }

  function mmss(ms) {
    var s = Math.max(0, Math.round(ms / 1000));
    return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
  }

  /**
   * Mascara um JID como o daemon faz (`maskNumber`): DDI, DDD e os 4 últimos dígitos.
   * LID é identificador opaco e nunca vira telefone.
   */
  function maskPhone(jid) {
    if (!jid) return '';
    var parts = jid.split('@');
    var local = (parts[0] || '').split(':')[0];
    var domain = parts[1] || '';
    if (domain === 'g.us') return t('phone.group');
    if (domain === 'broadcast' || domain === 'newsletter') return domain;
    if (domain !== 's.whatsapp.net' && domain !== 'c.us') return t('phone.none');
    var digits = local.replace(/\D/g, '');
    if (digits.length <= 4) return '****' + digits;
    var area = digits.length >= 10 ? digits.slice(2, 4) : '';
    return ('+' + digits.slice(0, 2) + ' ' + area + ' ****-' + digits.slice(-4)).replace(/\s+/g, ' ');
  }

  function isGroup(jid) { return /@g\.us$/.test(jid || ''); }

  function chatLabel(jid, name) { return name || maskPhone(jid) || '-'; }

  function initials(name) {
    var clean = String(name || '?').replace(/[^\p{L}\p{N}\s]/gu, ' ').trim();
    var parts = clean.split(/\s+/).filter(Boolean);
    if (!parts.length) return '#';
    return parts.slice(0, 2).map(function (p) { return p.charAt(0); }).join('').toUpperCase();
  }

  var toastTimer;
  function toast(msg) {
    var box = $('toast');
    box.textContent = msg;
    box.classList.add('on');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { box.classList.remove('on'); }, 3200);
  }

  function copyText(text, okMsg) {
    var done = function () { toast(okMsg); };
    if (navigator.clipboard && window.isSecureContext !== false) {
      navigator.clipboard.writeText(text).then(done, function () { toast(t('copy.manual', { text: text })); });
    } else {
      toast(t('copy.manual', { text: text }));
    }
  }

  function setEmpty(panelId, isEmpty) {
    var p = $(panelId);
    if (p) p.classList.toggle('is-empty', !!isEmpty);
  }

  // ------------------------------------------------------------------ auth

  function getToken() { try { return localStorage.getItem(TOKEN_KEY); } catch (e) { return null; } }
  function setToken(t) { try { localStorage.setItem(TOKEN_KEY, t); } catch (e) { /* storage indisponível */ } }
  function clearToken() { try { localStorage.removeItem(TOKEN_KEY); } catch (e) { /* ignora */ } }

  function showAuthScreen(message) {
    stopEvents();
    $('auth-screen').classList.remove('hidden');
    $('app').classList.add('hidden');
    var err = $('auth-error');
    err.textContent = message || '';
    err.classList.toggle('hidden', !message);
    $('token-input').value = '';
    $('token-input').focus();
  }

  function showApp() {
    $('auth-screen').classList.add('hidden');
    $('app').classList.remove('hidden');
  }

  // ----------------------------------------------------------------- fetch

  /** Chama a API do daemon com o token. Erro HTTP vira exceção com `code` e `http`. */
  function apiFetch(path, opts) {
    opts = opts || {};
    var method = opts.method || 'GET';
    if (MOCK) return window.WA_MOCK.fetch(path, method, opts.body, MOCK, state);
    var headers = { Authorization: 'Bearer ' + getToken(), 'X-WA-Agent': AGENT };
    if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
    return fetch(DEFAULT_BASE + path, {
      method: method,
      headers: headers,
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined
    }).then(function (res) {
      if (res.status === 401) {
        clearToken();
        var e = new Error('UNAUTHORIZED');
        e.code = 'UNAUTHORIZED';
        throw e;
      }
      return res.json().catch(function () { return null; }).then(function (data) {
        if (!res.ok) {
          var err = new Error((data && data.error && data.error.message) || ('HTTP ' + res.status));
          err.code = (data && data.error && data.error.code) || 'HTTP_ERROR';
          err.detail = (data && data.error && data.error.detail) || null;
          err.http = true;
          throw err;
        }
        return data;
      });
    });
  }

  // ------------------------------------------------------------ identidade

  /*
   * Cada daemon serve um número só. A identidade (nome, cor, caminho do token) vem de
   * /health, que não pede token: assim até a tela de login diz de qual número ela é.
   */
  var identityLoaded = false;

  function loadIdentity() {
    var req = MOCK
      ? window.WA_MOCK.fetch('/health', 'GET', undefined, MOCK, state)
      : fetch(DEFAULT_BASE + '/health').then(function (res) { return res.ok ? res.json() : null; });
    return req.then(function (health) {
      if (!health) return;
      applyIdentity(health.account);
      identityLoaded = true;
    }).catch(function () { /* fora do ar: tenta de novo no próximo refresh */ });
  }

  function applyIdentity(account) {
    account = account || {};
    var label = account.label || null;
    var color = account.color || null;
    var root = document.documentElement;
    if (color) {
      root.style.setProperty('--account-color', color);
      root.style.setProperty('--account-ink', contrastText(color));
      root.setAttribute('data-account-color', '');
    } else {
      root.style.removeProperty('--account-color');
      root.style.removeProperty('--account-ink');
      root.removeAttribute('data-account-color');
    }
    ['brand-account', 'auth-account'].forEach(function (id) {
      var node = $(id);
      node.textContent = label || '';
      var switcherOn = id === 'brand-account' && !$('account-switch').classList.contains('hidden');
      node.classList.toggle('hidden', !label || switcherOn);
    });
    document.title = label ? t('title.account', { label: label }) : t('title');
    if (account.tokenPath) $('auth-token-path').textContent = tildify(account.tokenPath);
    setFavicon(color || '#6fd3ff', label);
  }

  /** Favicon de bolinha na cor da conta com a inicial: distingue as abas lado a lado. */
  function setFavicon(color, label) {
    var initial = label ? label.trim().charAt(0).toUpperCase().replace(/[<>&"]/g, '') : '';
    var svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">' +
      '<circle cx="32" cy="32" r="30" fill="' + color + '"/>' +
      (initial
        ? '<text x="32" y="44" font-family="Helvetica,Arial,sans-serif" font-size="34" font-weight="700" ' +
          'text-anchor="middle" fill="' + contrastText(color) + '">' + initial + '</text>'
        : '') + '</svg>';
    $('favicon').href = 'data:image/svg+xml,' + encodeURIComponent(svg);
  }

  /** Texto escuro ou branco sobre a cor, pelo maior contraste (WCAG). */
  function contrastText(hex) {
    var rgb = [1, 3, 5].map(function (i) {
      var c = parseInt(hex.slice(i, i + 2), 16) / 255;
      return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
    });
    var lum = 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2];
    return (lum + 0.05) / 0.05 > 1.05 / (lum + 0.05) ? '#06222e' : '#ffffff';
  }

  function tildify(path) {
    return path.replace(/^\/Users\/[^/]+/, '~').replace(/^\/home\/[^/]+/, '~');
  }

  // --------------------------------------------------------- seletor de conta

  /*
   * Com mais de um número na máquina (WA_BRIDGE_INSTANCES), o daemon lista as contas em
   * /instances e o rótulo do topo vira um seletor. Cada conta é um link para o painel do
   * daemon dela: nenhum token passa de uma conta para a outra, cada origem pede o seu.
   */
  var INSTANCE_STATE = {
    open: 'var(--ok)',
    pairing: 'var(--warn)',
    connecting: 'var(--warn)',
    close: 'var(--err)',
    offline: 'var(--err)',
    unknown: 'var(--text-3)'
  };
  var HEX_COLOR = /^#[0-9a-fA-F]{6}$/;

  /** Busca a lista à parte do refresh: falha aqui só esconde o seletor até o próximo ciclo. */
  function loadInstances() {
    apiFetch('/instances').then(function (res) {
      renderSwitcher((res && res.instances) || []);
    }, function (err) {
      if (!err || err.code !== 'UNAUTHORIZED') renderSwitcher([]);
    });
  }

  /**
   * Endereço do painel de outra conta, na mesma origem em que este está aberto: na porta do
   * daemon se a página veio direto dele, na porta pública (tailnet) se veio por ela.
   */
  function instanceHref(inst, self) {
    if (inst.self) return null;
    if (MOCK) {
      return '?mock=' + encodeURIComponent(MOCK) + '&port=' + inst.port +
        '&label=' + encodeURIComponent(inst.label || '') + '&color=' + encodeURIComponent(inst.color || '');
    }
    var current = location.port ? Number(location.port) : (location.protocol === 'https:' ? 443 : 80);
    var port = null;
    if (current === self.port) port = inst.port;
    else if (self.publicPort && current === self.publicPort) port = inst.publicPort;
    if (!port) return null;
    return location.protocol + '//' + location.hostname + ':' + port + '/dashboard/';
  }

  function renderSwitcher(list) {
    var menu = $('account-menu');
    if (!menu.classList.contains('hidden')) { state.pendingInstances = list; return; }
    var self = list.filter(function (i) { return i.self; })[0];
    var on = list.length >= 2 && !!self;
    $('account-switch').classList.toggle('hidden', !on);
    $('brand-account').classList.toggle('hidden', on || !$('brand-account').textContent);
    if (!on) return;

    $('account-btn-label').textContent = self.label || t('account.port', { port: self.port });
    clear(menu);
    list.forEach(function (inst) {
      var href = instanceHref(inst, self);
      var item = el(href ? 'a' : 'div', 'account-item');
      item.setAttribute('role', 'menuitem');
      if (href) item.href = href;
      if (inst.self) item.setAttribute('aria-current', 'true');
      else if (!href) item.setAttribute('aria-disabled', 'true');

      var dot = el('span', 'dot');
      if (inst.color && HEX_COLOR.test(inst.color)) dot.style.setProperty('--dot', inst.color);
      item.appendChild(dot);
      item.appendChild(el('span', 'name', inst.label || t('account.port', { port: inst.port })));
      var known = INSTANCE_STATE[inst.state] ? inst.state : 'unknown';
      var stateName = t('session.' + known);
      var meta = el('span', 'meta', inst.self || href ? stateName : t('account.noAddress', { state: stateName }));
      meta.style.setProperty('--state', INSTANCE_STATE[known]);
      item.appendChild(meta);
      if (inst.self) item.appendChild(icon('i-check', 'tick'));
      menu.appendChild(item);
    });
  }

  function openAccountMenu() {
    $('account-menu').classList.remove('hidden');
    $('account-btn').setAttribute('aria-expanded', 'true');
    var first = $('account-menu').querySelector('a.account-item') || $('account-menu').querySelector('.account-item');
    if (first && first.focus) first.focus();
  }

  function closeAccountMenu(returnFocus) {
    if ($('account-menu').classList.contains('hidden')) return;
    $('account-menu').classList.add('hidden');
    $('account-btn').setAttribute('aria-expanded', 'false');
    if (returnFocus) $('account-btn').focus();
    if (state.pendingInstances) {
      var list = state.pendingInstances;
      state.pendingInstances = null;
      renderSwitcher(list);
    }
  }

  function bindAccountMenu() {
    $('account-btn').addEventListener('click', function (ev) {
      ev.stopPropagation();
      if ($('account-menu').classList.contains('hidden')) openAccountMenu(); else closeAccountMenu(false);
    });
    $('account-menu').addEventListener('click', function (ev) {
      if (ev.target.closest('a.account-item')) closeAccountMenu(false);
    });
    $('account-menu').addEventListener('keydown', function (ev) {
      if (ev.key !== 'ArrowDown' && ev.key !== 'ArrowUp') return;
      ev.preventDefault();
      var links = Array.prototype.slice.call(this.querySelectorAll('a.account-item'));
      if (!links.length) return;
      var i = links.indexOf(document.activeElement);
      links[(i + (ev.key === 'ArrowDown' ? 1 : -1) + links.length) % links.length].focus();
    });
    document.addEventListener('click', function (ev) {
      if (!ev.target.closest('#account-switch')) closeAccountMenu(false);
    });
    // Tab para fora do menu fecha também: aberto, ele segura a lista no estado antigo. Só
    // quando o foco vai para outro elemento: no Safari o clique no botão não dá foco a ele
    // (relatedTarget nulo), e clique fora já fecha pelo handler acima.
    $('account-switch').addEventListener('focusout', function (ev) {
      if (ev.relatedTarget && !this.contains(ev.relatedTarget)) closeAccountMenu(false);
    });
    document.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape' && !$('account-menu').classList.contains('hidden')) closeAccountMenu(true);
    });
  }

  // ---------------------------------------------------------------- refresh

  function refreshAll() {
    if (state.inFlight) { state.refreshQueued = true; return; }
    state.inFlight = true;
    state.nextRefreshAt = Date.now() + REFRESH_MS;
    var startedAt = Date.now();
    Promise.all([
      apiFetch('/metrics/summary?window=' + state.windowMs),
      apiFetch(callsPath()),
      apiFetch('/metrics/audit?limit=' + state.auditLimit),
      apiFetch('/session'),
      apiFetch('/gate'),
      apiFetch('/status')
    ]).then(function (r) {
      setOffline(false);
      state.data = {
        summary: r[0] || {},
        calls: (r[1] && r[1].calls) || [],
        audit: (r[2] && r[2].events) || [],
        session: r[3] || {},
        gate: r[4] || { drafts: [], sends: [] },
        status: r[5] || {}
      };
      state.dataAt = startedAt;
      if (!identityLoaded) loadIdentity();
      renderAll();
      refreshInbox();
      refreshAuto();
      loadInstances();
      state.lastUpdated = Date.now();
      startEvents();
    }).catch(function (err) {
      if (err && err.code === 'UNAUTHORIZED') {
        showAuthScreen(t('auth.invalid'));
        return;
      }
      if (err && err.http) {
        toast(t('daemon.error', { msg: err.message }));
        return;
      }
      setOffline(true, err);
    }).then(function () {
      state.inFlight = false;
      tick();
      if (state.refreshQueued) {
        state.refreshQueued = false;
        refreshAll();
      }
    });
  }

  /** With "só erros" on, lists the failed calls of the same window the Erros KPI counts. */
  function callsPath() {
    var path = '/metrics/calls?limit=' + state.callsLimit;
    return state.callsErrorsOnly ? path + '&errors=true&window=' + state.windowMs : path;
  }

  function setCallsErrorsOnly(on) {
    state.callsErrorsOnly = on;
    $('calls-errors').setAttribute('aria-pressed', String(on));
    refreshAll();
  }

  function setOffline(off, err) {
    state.offline = off;
    if (off) {
      var host = DEFAULT_BASE.replace(/^https?:\/\//, '');
      $('banner-text').textContent = state.lastUpdated
        ? t('banner.stale', { host: host, time: fmtClock(state.lastUpdated) })
        : t('banner.noAnswer', { host: host });
      $('state-name').textContent = t('daemon.down');
      $('hero').style.setProperty('--state-color', 'var(--err)');
      stopEvents();
    }
    updateBodyState();
  }

  function updateBodyState() {
    var session = state.data.session || {};
    document.body.dataset.state = state.offline ? 'offline' : (session.state === 'pairing' ? 'pairing' : 'normal');
  }

  function renderAll() {
    var d = state.data;
    updateBodyState();
    renderHero(d.session, d.gate, d.summary);
    renderPairing(d.session, d.status);
    renderDrafts(d.gate);
    renderSends(d.gate);
    syncThreadWithGate(d.gate);
    renderFeed();
    renderKpis(d.summary);
    renderChart(d.summary, d.gate);
    renderAgents(d.summary);
    renderTools(d.summary);
    renderAudit(d.audit);
    renderCalls(d.calls);
    renderHealth(d.status);
    var st = d.status || {};
    $('footer-version').textContent = st.version ? 'v' + st.version + ' · schema ' + st.schemaVersion : '';
  }

  // ------------------------------------------------------------------ sessão

  var SESSION = {
    open: 'var(--ok)',
    pairing: 'var(--warn)',
    connecting: 'var(--warn)',
    close: 'var(--err)'
  };

  function renderHero(session, gate, summary) {
    session = session || {};
    gate = gate || { drafts: [], sends: [] };
    var known = !!SESSION[session.state];
    $('state-name').textContent = known ? t('session.' + session.state) : t('session.none');
    $('hero').style.setProperty('--state-color', known ? SESSION[session.state] : 'var(--text-3)');

    var who = $('who');
    clear(who);
    if (session.me) {
      if (session.me.name) who.appendChild(document.createTextNode(session.me.name + ' · '));
      who.appendChild(el('span', 'num', maskPhone(session.me.jid)));
    }
    $('since').textContent = !session.since ? '' : (session.state === 'open'
      ? t('session.sinceUp', { when: fmtDayTime(session.since), uptime: fmtUptime(session.since) })
      : t('session.since', { when: fmtDayTime(session.since) }));
    var errBox = $('session-error');
    var showErr = session.lastError && session.state !== 'open';
    errBox.textContent = showErr ? session.lastError : '';
    errBox.classList.toggle('hidden', !showErr);

    var max = gate.sendsPerHour || 10;
    var used = gate.sendsLastHour || 0;
    $('sent-hour').textContent = String(used);
    $('sent-limit').textContent = ' / ' + max;
    var slots = $('slots');
    clear(slots);
    var n = Math.min(max, 30);
    slots.style.setProperty('--slots', n);
    for (var i = 0; i < n; i++) slots.appendChild(el('i', i < used ? 'on' : ''));
    slots.classList.toggle('near', used >= Math.ceil(max * 0.8) && used < max);
    slots.classList.toggle('full', used >= max);
    $('sent-hint').textContent = used >= max
      ? t('gauge.sentFull')
      : t('gauge.sentFree', { n: max - used });

    var quiet = gate.quietHours || { active: false, window: '' };
    var q = $('quiet');
    q.textContent = quiet.active ? t('gauge.quietOn') : t('gauge.quietOff');
    q.classList.toggle('on', !!quiet.active);
    var span = (quiet.window || '').split('-');
    $('quiet-hint').textContent = span.length === 2
      ? t('gauge.quietWindow', { from: span[0], to: span[1] })
      : t('gauge.quietHint');

    $('pending-count').textContent = String((gate.drafts || []).length);
    var blocked = (summary && summary.totals && summary.totals.blocked) || 0;
    var sends = (gate.sends || []).length;
    $('gate-hint').textContent = t('gauge.gateHint', { sends: tn('gauge.sends', sends), blocked: tn('gauge.blocked', blocked) });
  }

  function renderPairing(session, status) {
    session = session || {};
    var qr = session.qrDataUrl || null;
    if (qr && qr !== state.lastQr) {
      state.lastQr = qr;
      state.qrSeenAt = Date.now();
      $('qr-image').src = qr;
    }
    var days = status && typeof status.historyDays === 'number' ? status.historyDays : 7;
    $('history-days').textContent = days > 0 ? tn('days', days) : t('pair.noDays');
  }

  // ------------------------------------------------------------------- gate

  var WARNING_CLASS = { NEVER_CONTACTED: 'warn', QUIET_HOURS: 'warn', GROUP_CHAT: '', LARGE_TEXT: '' };

  var GATE_ERRORS = {
    CONFIRMATION_REQUIRED: true, DRAFT_ALREADY_PENDING: true, DRAFT_NOT_FOUND: true, BLOCKED: true,
    SHUTTING_DOWN: true, WRONG_DRAFT_ACTION: true, VALIDATION: true, INTERNAL: true,
    GROUP_NOT_SYNCED: true, MEDIA_NOT_FOUND: true, MEDIA_PATH_FORBIDDEN: true
  };
  var RATE_SCOPES = { hour: true, day: true, chat: true, new_contacts: true, whatsapp_quota: true };

  function appendWarningChips(chips, warnings) {
    (warnings || []).forEach(function (w) {
      var known = WARNING_CLASS[w] != null;
      chips.appendChild(el('span', 'chip ' + (known ? WARNING_CLASS[w] : ''), known ? t('warning.' + w) : w));
    });
  }

  /** What to tell the human, and what to do next, when the gate refuses a draft or a confirm. */
  function gateErrorText(err) {
    if (!err || !err.http) return t('gateerr.offline');
    var detail = err.detail || {};
    if (err.code === 'RATE_LIMITED') {
      var scope = RATE_SCOPES[detail.scope] ? detail.scope : 'other';
      return t('gateerr.RATE_LIMITED.' + scope, { time: mmss(detail.retryAfterMs || 0), msg: err.message });
    }
    return GATE_ERRORS[err.code]
      ? t('gateerr.' + err.code, { msg: err.message })
      : t('gateerr.other', { code: err.code, msg: err.message });
  }

  /** An expired token sends the human back to the login; reports whether that happened. */
  function authFailed(err) {
    if (!err || err.code !== 'UNAUTHORIZED') return false;
    showAuthScreen(t('auth.invalid'));
    return true;
  }

  var ACKS = [['NEVER_CONTACTED', 'gate.ackNever'], ['QUIET_HOURS', 'gate.ackQuiet']];

  /**
   * The extra confirmations a draft asks for (first contact, quiet hours), as checkboxes
   * the human ticks before the confirm button unlocks. `ticks` keeps them across renders.
   */
  function confirmExtras(warnings, ticks, onChange) {
    var needed = ACKS.filter(function (a) { return (warnings || []).indexOf(a[0]) !== -1; });
    var box = el('div', 'checks');
    needed.forEach(function (a) {
      var label = el('label', 'check');
      var cb = el('input');
      cb.type = 'checkbox';
      cb.checked = !!ticks[a[0]];
      cb.addEventListener('change', function () { ticks[a[0]] = cb.checked; onChange(); });
      label.appendChild(cb);
      label.appendChild(el('span', '', t(a[1])));
      box.appendChild(label);
    });
    var has = function (code) { return needed.some(function (a) { return a[0] === code; }) && !!ticks[code]; };
    return {
      node: needed.length ? box : null,
      ready: function () { return needed.every(function (a) { return !!ticks[a[0]]; }); },
      body: function () {
        var body = {};
        if (has('QUIET_HOURS')) body.urgent = true;
        if (has('NEVER_CONTACTED')) body.acknowledge = ['NEVER_CONTACTED'];
        return body;
      }
    };
  }

  function renderDrafts(gate) {
    var drafts = (gate && gate.drafts) || [];
    var box = $('drafts');
    clear(box);
    setEmpty('panel-drafts', drafts.length === 0);
    var ttl = (gate && gate.draftTtlMs) || 300000;
    var live = {};
    drafts.forEach(function (d) { live[d.id] = state.draftAcks[d.id] || {}; });
    state.draftAcks = live;
    Object.keys(state.draftBusy).forEach(function (id) { if (!live[id]) delete state.draftBusy[id]; });
    drafts.forEach(function (d) {
      var it = el('div', 'item');
      var top = el('div', 'item-top');
      top.appendChild(el('span', 'name', d.name || d.maskedNumber));
      if (d.name) top.appendChild(el('span', 'num', d.maskedNumber));
      top.appendChild(el('span', 'end', d.agent || t('drafts.agent')));
      it.appendChild(top);
      (d.bubbles || []).forEach(function (b) { it.appendChild(el('div', 'bubble', b)); });
      var chips = el('div', 'chips');
      if (d.action === 'edit') chips.appendChild(el('span', 'chip', t('drafts.edit')));
      if (d.action === 'delete') chips.appendChild(el('span', 'chip warn', t('drafts.delete')));
      if (d.mediaPath) {
        var mc = el('span', 'chip');
        mc.appendChild(icon('i-file'));
        mc.appendChild(document.createTextNode(d.mediaPath.split('/').pop()));
        chips.appendChild(mc);
      }
      appendWarningChips(chips, d.warnings);
      if (d.mentions) chips.appendChild(el('span', 'chip', tn('drafts.mentions', d.mentions)));
      if (chips.childNodes.length) it.appendChild(chips);

      var sendDraft = !d.action || d.action === 'send';
      var acks = state.draftAcks[d.id] || (state.draftAcks[d.id] = {});
      var busy = function () { return !!state.draftBusy[d.id]; };
      var extras = confirmExtras(sendDraft ? d.warnings : [], acks, function () { approve.disabled = busy() || !extras.ready(); });
      if (extras.node) it.appendChild(extras.node);

      var foot = el('div', 'item-foot');
      var bar = el('div', 'bar');
      var fill = el('i');
      bar.appendChild(fill);
      foot.appendChild(bar);
      var left = el('span', 'mono muted-note');
      foot.appendChild(left);
      var discard = el('button', 'btn sm danger', t('drafts.discard'));
      discard.disabled = busy();
      discard.addEventListener('click', function () {
        state.draftBusy[d.id] = true;
        discard.disabled = true;
        approve.disabled = true;
        apiFetch('/gate/drafts/' + encodeURIComponent(d.id) + '/discard', { method: 'POST' }).then(function () {
          toast(t('drafts.discarded'));
          refreshAll();
        }, function (err) {
          delete state.draftBusy[d.id];
          toast(err.code === 'DRAFT_NOT_FOUND' ? t('drafts.gone') : t('drafts.discardFailed', { msg: err.message }));
          refreshAll();
        });
      });
      foot.appendChild(discard);
      var approve = el('button', 'btn sm primary', t('drafts.approve'));
      approve.disabled = busy() || !extras.ready();
      approve.addEventListener('click', function () {
        state.draftBusy[d.id] = true;
        approve.disabled = true;
        discard.disabled = true;
        apiFetch('/gate/drafts/' + encodeURIComponent(d.id) + '/confirm', { method: 'POST', body: extras.body() }).then(function () {
          toast(t('drafts.approved'));
          refreshAll();
        }, function (err) {
          delete state.draftBusy[d.id];
          if (authFailed(err)) return;
          toast(gateErrorText(err));
          refreshAll();
        });
      });
      if (sendDraft) foot.appendChild(approve);
      it.appendChild(foot);
      it.dataset.expires = String(d.expiresAt);
      it.dataset.ttl = String(ttl);
      box.appendChild(it);
    });
    if (drafts.length) box.appendChild(el('p', 'muted-note', t('drafts.footnote')));
    updateCountdowns();
  }

  function updateCountdowns() {
    var now = Date.now();
    Array.prototype.forEach.call(document.querySelectorAll('.item[data-expires]'), function (it) {
      var left = Number(it.dataset.expires) - now;
      var ttl = Number(it.dataset.ttl) || 300000;
      var bar = it.querySelector('.bar');
      bar.firstChild.style.width = Math.max(0, Math.min(100, left / ttl * 100)) + '%';
      bar.classList.toggle('warn', left < 60000);
      it.querySelector('.item-foot .mono').textContent = left > 0 ? t('drafts.expiresIn', { time: mmss(left) }) : t('drafts.expired');
    });
  }

  var STAGES = { queued: true, reading: true, typing: true, sending: true };

  function renderSends(gate) {
    var sends = (gate && gate.sends) || [];
    var box = $('sends');
    clear(box);
    setEmpty('panel-sends', sends.length === 0);
    sends.forEach(function (s) {
      var it = el('div', 'item');
      var top = el('div', 'item-top');
      top.appendChild(el('span', 'name', chatLabel(s.chatJid, s.name)));
      top.appendChild(el('span', 'end', s.agent || t('drafts.agent')));
      it.appendChild(top);
      var foot = el('div', 'item-foot');
      var dots = el('div', 'dots');
      var total = Math.max(1, s.bubblesTotal || 1);
      for (var i = 0; i < total; i++) {
        var cls = i < s.bubblesSent ? 'sent' : (i === s.bubblesSent && s.stage !== 'queued' ? 'typing' : '');
        dots.appendChild(el('i', cls));
      }
      foot.appendChild(dots);
      foot.appendChild(el('span', 'muted-note', tn('sends.progress', total, { sent: s.bubblesSent, stage: STAGES[s.stage] ? t('stage.' + s.stage) : s.stage })));
      var cancel = el('button', 'btn sm danger', t('sends.cancel'));
      cancel.addEventListener('click', function () {
        cancel.disabled = true;
        apiFetch('/send/cancel', { method: 'POST', body: { sendId: s.sendId } }).then(function (res) {
          toast(res && res.cancelled ? t('sends.cancelled') : t('sends.finished'));
          refreshAll();
        }, function (err) {
          cancel.disabled = false;
          toast(t('sends.cancelFailed', { msg: err.message }));
        });
      });
      foot.appendChild(cancel);
      it.appendChild(foot);
      box.appendChild(it);
    });
  }

  // --------------------------------------------------------------- ao vivo

  /*
   * O stream /events é Server-Sent Events, mas o EventSource do navegador não manda
   * header de autorização. Por isso lemos o stream com fetch, que manda o token.
   */
  function startEvents() {
    if (state.paused || state.eventsCtl || state.offline) return;
    if (MOCK) {
      if (!state.mockFeed && MOCK !== 'empty') {
        state.mockFeed = window.WA_MOCK.startFeed(onLiveMessage);
      }
      return;
    }
    var ctl = new AbortController();
    state.eventsCtl = ctl;
    fetch(DEFAULT_BASE + '/events', {
      headers: { Authorization: 'Bearer ' + getToken(), 'X-WA-Agent': AGENT, Accept: 'text/event-stream' },
      signal: ctl.signal
    }).then(function (res) {
      if (!res.ok || !res.body) throw new Error('HTTP ' + res.status);
      $('live-sub').textContent = t('feed.sub');
      var reader = res.body.getReader();
      var decoder = new TextDecoder();
      var buf = '';
      function pump() {
        return reader.read().then(function (r) {
          if (r.done) throw new Error('stream encerrado');
          buf += decoder.decode(r.value, { stream: true });
          var frames = buf.split('\n\n');
          buf = frames.pop();
          frames.forEach(handleFrame);
          return pump();
        });
      }
      return pump();
    }).catch(function () {
      if (ctl.signal.aborted) return;
      state.eventsCtl = null;
      $('live-sub').textContent = t('feed.reconnecting');
      clearTimeout(state.eventsRetry);
      state.eventsRetry = setTimeout(startEvents, 5000);
    });
  }

  function stopEvents() {
    if (state.eventsCtl) state.eventsCtl.abort();
    state.eventsCtl = null;
    clearTimeout(state.eventsRetry);
    if (state.mockFeed) { clearInterval(state.mockFeed); state.mockFeed = null; }
  }

  function handleFrame(frame) {
    var type = 'message';
    var data = '';
    frame.split('\n').forEach(function (line) {
      if (line.indexOf('event: ') === 0) type = line.slice(7).trim();
      else if (line.indexOf('data: ') === 0) data += line.slice(6);
    });
    if (type !== 'message' || !data) return;
    try {
      onLiveMessage(JSON.parse(data));
    } catch (e) { /* frame malformado: ignora */ }
  }

  function onLiveMessage(payload) {
    if (!payload || !payload.message) return;
    addFeedItem(payload.message, payload.chatName, true);
    inboxOnMessage(payload.message);
  }

  function addFeedItem(message, chatName, fresh) {
    if (!message) return;
    state.feed.unshift({ message: message, chatName: chatName, fresh: fresh });
    if (state.feed.length > FEED_MAX) state.feed.length = FEED_MAX;
    renderFeed();
  }

  var MEDIA_ICON = { audio: 'i-mic', image: 'i-image', video: 'i-media', document: 'i-file', sticker: 'i-image' };

  /** The one-line content of a message: its text, or the media icon with caption or kind. */
  function fillPreview(node, m) {
    var mediaIcon = MEDIA_ICON[m.type];
    if (mediaIcon) node.appendChild(icon(mediaIcon));
    node.appendChild(el('span', '', mediaIcon ? (m.caption || t('media.' + m.type)) : (m.text || '[' + m.type + ']')));
  }

  function renderFeed() {
    var ul = $('feed');
    clear(ul);
    setEmpty('panel-live', state.feed.length === 0);
    state.feed.forEach(function (item) {
      var m = item.message;
      var title = chatLabel(m.chatJid, item.chatName);
      var li = el('li', item.fresh ? 'enter' : '');
      item.fresh = false;
      li.appendChild(el('span', 'avatar', initials(title)));
      var meta = el('div', 'meta');
      var l1 = el('div', 'line1');
      l1.appendChild(el('span', 'chat', title));
      if (isGroup(m.chatJid) && m.senderName) l1.appendChild(el('span', 'sender', m.senderName));
      meta.appendChild(l1);
      var pv = el('div', 'preview');
      fillPreview(pv, m);
      meta.appendChild(pv);
      li.appendChild(meta);
      var when = el('time', '', relTime(m.ts));
      when.dataset.ts = String(m.ts);
      li.appendChild(when);
      ul.appendChild(li);
    });
  }

  // ------------------------------------------------------------------ unread

  /*
   * Unread chats on the left, the open conversation on the right. Opening a chat never
   * marks it as read: that is the explicit button. A reply goes through the same gate the
   * agents use: /send/draft, the preview, and only then /send/confirm.
   */
  var INBOX_MAX = 20;
  var THREAD_MAX = 30;
  var inbox = {
    chats: [],
    previews: {},
    open: null,
    messages: null,
    signature: null,
    loadSeq: 0,
    media: {},
    draft: null,
    draftAt: 0,
    acks: {},
    sendId: null,
    sendAt: 0,
    busy: false,
    reloadTimer: null,
    reloadOpen: false
  };

  function refreshInbox() {
    loadInbox();
    if (inbox.open) loadThread();
  }

  function loadInbox() {
    apiFetch('/chats?only_unread=true&limit=' + INBOX_MAX).then(function (res) {
      inbox.chats = (res && res.chats) || [];
      renderInboxList();
      inbox.chats.forEach(loadPreview);
    }, function () { /* the main refresh already reports a daemon that is down */ });
  }

  /** The last message of a chat, fetched once per new message and kept for the list. */
  function loadPreview(chat) {
    var known = inbox.previews[chat.jid];
    if (!chat.lastMessageAt || (known && known.at >= chat.lastMessageAt)) return;
    inbox.previews[chat.jid] = { at: chat.lastMessageAt, message: known ? known.message : null };
    apiFetch('/messages?chat=' + encodeURIComponent(chat.jid) + '&limit=1').then(function (res) {
      var last = res && res.messages && res.messages[0];
      if (!last) return;
      inbox.previews[chat.jid] = { at: Math.max(chat.lastMessageAt, last.ts), message: last };
      renderInboxList();
    }, function () { delete inbox.previews[chat.jid]; });
  }

  function inboxOnMessage(message) {
    inbox.previews[message.chatJid] = { at: message.ts, message: message };
    if (inbox.open && inbox.open.jid === message.chatJid) inbox.reloadOpen = true;
    clearTimeout(inbox.reloadTimer);
    inbox.reloadTimer = setTimeout(function () {
      var reload = inbox.reloadOpen;
      inbox.reloadOpen = false;
      loadInbox();
      if (reload && inbox.open) loadThread();
    }, 400);
  }

  function renderInboxList() {
    var ul = $('inbox-list');
    var focused = document.activeElement && ul.contains(document.activeElement) ? document.activeElement.dataset.jid : null;
    clear(ul);
    var list = inbox.chats.slice();
    if (inbox.open && !list.some(function (c) { return c.jid === inbox.open.jid; })) list.unshift(inbox.open);
    setEmpty('panel-inbox', list.length === 0);
    list.forEach(function (c) {
      var title = chatLabel(c.phoneJid || c.jid, c.name);
      var li = el('li');
      var btn = el('button', 'inbox-chat');
      btn.type = 'button';
      btn.dataset.jid = c.jid;
      if (inbox.open && inbox.open.jid === c.jid) btn.setAttribute('aria-current', 'true');
      btn.appendChild(el('span', 'avatar', initials(title)));
      var meta = el('span', 'meta');
      var l1 = el('span', 'line1');
      l1.appendChild(el('span', 'chat', title));
      if (c.lastMessageAt) {
        var when = el('time', '', relTime(c.lastMessageAt));
        when.dataset.ts = String(c.lastMessageAt);
        l1.appendChild(when);
      }
      meta.appendChild(l1);
      var pv = el('span', 'preview');
      var last = (inbox.previews[c.jid] || {}).message;
      if (last) fillPreview(pv, last);
      meta.appendChild(pv);
      btn.appendChild(meta);
      if (c.unreadCount > 0) {
        var badge = el('span', 'badge', c.unreadCount > 99 ? '99+' : String(c.unreadCount));
        badge.setAttribute('aria-label', tn('inbox.unread', c.unreadCount));
        btn.appendChild(badge);
      }
      btn.addEventListener('click', function () { openThread(c); });
      li.appendChild(btn);
      ul.appendChild(li);
      if (focused === c.jid) btn.focus();
    });
  }

  function openThread(chat) {
    if (inbox.open && inbox.open.jid === chat.jid) return;
    inbox.open = { jid: chat.jid, phoneJid: chat.phoneJid || null, name: chat.name || null, isGroup: !!chat.isGroup, unreadCount: 0, lastMessageAt: chat.lastMessageAt || null };
    resetThread();
    renderInboxList();
    renderThread();
    loadThread();
  }

  function closeThread() {
    inbox.open = null;
    resetThread();
    renderInboxList();
    renderThread();
  }

  /** A preview left behind stays pending in the gate, in the awaiting approval panel. */
  function resetThread() {
    inbox.loadSeq++;
    inbox.messages = null;
    inbox.signature = null;
    inbox.draft = null;
    inbox.acks = {};
    inbox.sendId = null;
    inbox.busy = false;
    $('reply-text').value = '';
    setThreadError('');
  }

  function setThreadError(text) {
    var box = $('thread-error');
    box.textContent = text;
    box.classList.toggle('hidden', !text);
  }

  function loadThread() {
    var chat = inbox.open;
    var seq = ++inbox.loadSeq;
    apiFetch('/messages?chat=' + encodeURIComponent(chat.jid) + '&limit=' + THREAD_MAX).then(function (res) {
      if (seq !== inbox.loadSeq) return;
      var messages = ((res && res.messages) || []).slice().reverse();
      var signature = messages.map(function (m) { return [m.id, m.editedAt, m.deletedAt, m.mediaState].join(':'); }).join('|');
      if (signature === inbox.signature) return;
      // Someone reading older messages keeps their place when a new one arrives.
      var ol = $('thread-messages');
      var follow = !inbox.messages || ol.scrollHeight - ol.scrollTop - ol.clientHeight < 40;
      inbox.messages = messages;
      inbox.signature = signature;
      renderThreadMessages(follow);
    }, function (err) {
      if (seq !== inbox.loadSeq || authFailed(err) || inbox.messages) return;
      var ol = $('thread-messages');
      clear(ol);
      ol.appendChild(el('li', 'note', err && err.http ? t('inbox.loadFailed', { msg: err.message }) : t('daemon.downDot')));
    });
  }

  function renderThread() {
    var chat = inbox.open;
    $('thread-empty').classList.toggle('hidden', !!chat);
    $('thread-view').classList.toggle('hidden', !chat);
    if (!chat) return;
    $('thread-name').textContent = chatLabel(chat.phoneJid || chat.jid, chat.name);
    $('thread-num').textContent = chat.name ? maskPhone(chat.phoneJid || chat.jid) : '';
    renderThreadMessages(true);
    renderThreadDraft();
  }

  function renderThreadMessages(toEnd) {
    var ol = $('thread-messages');
    var keep = ol.scrollTop;
    clear(ol);
    if (!inbox.messages) { ol.appendChild(el('li', 'note', t('inbox.loading'))); return; }
    if (!inbox.messages.length) { ol.appendChild(el('li', 'note', t('inbox.noMessages'))); return; }
    inbox.messages.forEach(function (m) { ol.appendChild(messageNode(m)); });
    ol.scrollTop = toEnd ? ol.scrollHeight : keep;
  }

  /** One message of the conversation. Everything from the daemon enters through textContent. */
  function messageNode(m) {
    var li = el('li', 'msg' + (m.fromMe ? ' me' : ''));
    var head = el('div', 'msg-head');
    var who = m.fromMe ? t('inbox.you') : (inbox.open.isGroup ? (m.senderName || maskPhone(m.senderPhoneJid || m.senderJid)) : '');
    if (who) head.appendChild(el('span', 'who', who));
    head.appendChild(el('time', '', fmtDayTime(m.ts)));
    if (m.editedAt && !m.deletedAt) head.appendChild(el('span', '', t('inbox.edited')));
    if (m.viewOnce) head.appendChild(el('span', '', t('inbox.viewOnce')));
    li.appendChild(head);

    var bubble = el('div', 'bubble');
    if (m.deletedAt) {
      bubble.classList.add('gone');
      bubble.textContent = t('inbox.deleted');
      li.appendChild(bubble);
      return li;
    }
    if (m.quotedText) bubble.appendChild(el('div', 'quote', m.quotedText));
    var body = el('div', 'body');
    fillPreview(body, m);
    bubble.appendChild(body);
    li.appendChild(bubble);

    if (m.hasMedia && (m.type === 'audio' || m.type === 'video')) {
      var media = inbox.media[m.id] || {};
      if (media.transcript != null) {
        li.appendChild(el('div', 'transcript', media.transcript || t('inbox.transcriptEmpty')));
      } else {
        var btn = el('button', 'link', media.loading ? t('inbox.transcribing') : t('inbox.transcribe'));
        btn.type = 'button';
        btn.disabled = !!media.loading;
        btn.addEventListener('click', function () { transcribe(m.id); });
        li.appendChild(btn);
      }
    }
    return li;
  }

  /** Materializes the media of a message to read its transcript. Local transcription is slow. */
  function transcribe(messageId) {
    inbox.media[messageId] = { loading: true };
    renderThreadMessages(false);
    apiFetch('/media/' + encodeURIComponent(messageId), { method: 'POST', body: { transcribe: true } }).then(function (res) {
      if (res && res.transcript != null) {
        inbox.media[messageId] = { transcript: res.transcript };
      } else {
        delete inbox.media[messageId];
        toast(t('inbox.mediaFailed', { msg: (res && res.error) || '-' }));
      }
      if (inbox.messages) renderThreadMessages(false);
    }, function (err) {
      delete inbox.media[messageId];
      if (authFailed(err)) return;
      toast(t('inbox.mediaFailed', { msg: err && err.http ? err.message : t('daemon.downDot') }));
      if (inbox.messages) renderThreadMessages(false);
    });
  }

  function markThreadRead() {
    var chat = inbox.open;
    var btn = $('thread-read');
    btn.disabled = true;
    apiFetch('/chats/' + encodeURIComponent(chat.jid) + '/read', { method: 'POST' }).then(function () {
      btn.disabled = false;
      toast(t('inbox.marked'));
      loadInbox();
    }, function (err) {
      btn.disabled = false;
      if (authFailed(err)) return;
      toast(t('inbox.markFailed', { msg: err && err.http ? err.message : t('daemon.downDot') }));
    });
  }

  /** Step one of a reply: ask the gate for a draft and show its preview. Nothing is sent. */
  function previewReply() {
    var text = $('reply-text').value;
    if (!text.trim() || inbox.busy || inbox.draft || inbox.sendId) return;
    var chat = inbox.open;
    inbox.busy = true;
    setThreadError('');
    renderThreadDraft();
    apiFetch('/send/draft', { method: 'POST', body: { to: chat.jid, text: text } }).then(function (draft) {
      if (inbox.open !== chat) return;
      inbox.busy = false;
      inbox.draft = draft;
      inbox.draftAt = Date.now();
      inbox.acks = {};
      renderThreadDraft();
      refreshAll();
    }, function (err) {
      if (inbox.open !== chat) return;
      inbox.busy = false;
      renderThreadDraft();
      if (authFailed(err)) return;
      setThreadError(gateErrorText(err));
    });
  }

  /** Step two: the explicit confirm. Only here does the message go out. */
  function confirmReply(body) {
    var chat = inbox.open;
    var draft = inbox.draft;
    inbox.busy = true;
    setThreadError('');
    renderThreadDraft();
    body.confirmToken = draft.confirmToken;
    apiFetch('/send/confirm', { method: 'POST', body: body }).then(function (res) {
      if (inbox.open !== chat) return;
      inbox.busy = false;
      inbox.draft = null;
      inbox.sendId = res && res.sendId;
      inbox.sendAt = Date.now();
      $('reply-text').value = '';
      renderThreadDraft();
      toast(t('inbox.queued'));
      refreshAll();
    }, function (err) {
      if (inbox.open !== chat) return;
      inbox.busy = false;
      if (err && err.code === 'DRAFT_NOT_FOUND') inbox.draft = null;
      renderThreadDraft();
      if (authFailed(err)) return;
      setThreadError(gateErrorText(err));
    });
  }

  function discardReply() {
    var chat = inbox.open;
    var draft = inbox.draft;
    inbox.busy = true;
    renderThreadDraft();
    var done = function () {
      if (inbox.open !== chat) return;
      inbox.busy = false;
      inbox.draft = null;
      renderThreadDraft();
      refreshAll();
    };
    apiFetch('/send/discard', { method: 'POST', body: { confirmToken: draft.confirmToken } }).then(function () {
      toast(t('inbox.discarded'));
      done();
    }, function (err) {
      if (err && err.code === 'DRAFT_NOT_FOUND') { done(); return; }
      if (inbox.open === chat) { inbox.busy = false; renderThreadDraft(); }
      if (authFailed(err)) return;
      setThreadError(gateErrorText(err));
    });
  }

  function cancelReply() {
    var sendId = inbox.sendId;
    apiFetch('/send/cancel', { method: 'POST', body: { sendId: sendId } }).then(function (res) {
      toast(res && res.cancelled ? t('sends.cancelled') : t('sends.finished'));
      refreshAll();
    }, function (err) {
      if (authFailed(err)) return;
      toast(t('sends.cancelFailed', { msg: err && err.http ? err.message : t('daemon.downDot') }));
    });
  }

  /** The preview the agents get (bubbles, warnings, masked number, delay) or the send in progress. */
  function renderThreadDraft() {
    var box = $('thread-draft');
    clear(box);
    var d = inbox.draft;
    box.classList.toggle('hidden', !d && !inbox.sendId);
    $('composer').classList.toggle('hidden', !!d || !!inbox.sendId);
    $('reply-preview').disabled = inbox.busy;
    $('reply-text').disabled = inbox.busy;

    if (!d) {
      if (!inbox.sendId) return;
      var sending = el('div', 'item');
      var row = el('div', 'item-foot');
      row.appendChild(el('span', 'muted-note', t('inbox.sending')));
      var cancel = el('button', 'btn sm danger end', t('sends.cancel'));
      cancel.type = 'button';
      cancel.addEventListener('click', cancelReply);
      row.appendChild(cancel);
      sending.appendChild(row);
      box.appendChild(sending);
      return;
    }

    var it = el('div', 'item');
    var top = el('div', 'item-top');
    top.appendChild(el('span', 'name', t('inbox.previewTitle')));
    top.appendChild(el('span', 'num', d.resolvedName ? t('inbox.previewTo', { name: d.resolvedName }) + ' · ' + d.maskedNumber : t('inbox.previewTo', { name: d.maskedNumber })));
    it.appendChild(top);
    (d.bubbles || []).forEach(function (b) { it.appendChild(el('div', 'bubble', b)); });
    var chips = el('div', 'chips');
    appendWarningChips(chips, d.warnings);
    if (chips.childNodes.length) it.appendChild(chips);
    it.appendChild(el('div', 'delay', t('inbox.delay', { time: mmss(d.estimatedDelayMs || 0) })));

    var extras = confirmExtras(d.warnings, inbox.acks, function () { confirm.disabled = inbox.busy || !extras.ready(); });
    if (extras.node) it.appendChild(extras.node);

    var foot = el('div', 'item-foot');
    var bar = el('div', 'bar');
    bar.appendChild(el('i'));
    foot.appendChild(bar);
    foot.appendChild(el('span', 'mono muted-note'));
    var discard = el('button', 'btn sm danger', t('drafts.discard'));
    discard.type = 'button';
    discard.disabled = inbox.busy;
    discard.addEventListener('click', discardReply);
    foot.appendChild(discard);
    var confirm = el('button', 'btn sm primary', t('inbox.confirm'));
    confirm.type = 'button';
    confirm.disabled = inbox.busy || !extras.ready();
    confirm.addEventListener('click', function () { confirmReply(extras.body()); });
    foot.appendChild(confirm);
    it.appendChild(foot);
    it.dataset.expires = String(d.expiresAt);
    it.dataset.ttl = String(Math.max(1, d.expiresAt - inbox.draftAt));
    box.appendChild(it);
    updateCountdowns();
  }

  /**
   * Keeps the open conversation in step with the gate. A preview that is no longer pending
   * (approved or discarded elsewhere, or expired) goes away, and so does the "sending" line
   * once the send finishes. Only a snapshot asked for after the action counts.
   */
  var SEND_ENDED = { 'send.completed': true, 'send.failed': true, 'send.cancelled': true };

  function syncThreadWithGate(gate) {
    if (!inbox.open) return;
    var changed = false;
    if (inbox.draft && !inbox.busy && state.dataAt > inbox.draftAt) {
      var pending = ((gate && gate.drafts) || []).some(function (d) { return d.chatJid === inbox.draft.chatJid; });
      if (!pending) { inbox.draft = null; changed = true; }
    }
    if (inbox.sendId && state.dataAt > inbox.sendAt) {
      var sendId = inbox.sendId;
      var running = ((gate && gate.sends) || []).some(function (s) { return s.sendId === sendId; });
      if (!running) {
        // A send that failed must not just vanish from the conversation. The audit is
        // fetched next to the gate and may be one refresh behind: wait for the event that
        // ends the send, for a few refreshes at most.
        var ended = ((state.data && state.data.audit) || []).filter(function (ev) {
          return SEND_ENDED[ev.action] && ev.detail && ev.detail.sendId === sendId;
        })[0];
        inbox.sendMisses = ended ? 0 : (inbox.sendMisses || 0) + 1;
        if (ended || inbox.sendMisses >= 3) {
          if (ended && ended.action === 'send.failed') setThreadError(t('inbox.sendFailed', { msg: String(ended.detail.error || '-') }));
          inbox.sendId = null;
          inbox.sendMisses = 0;
          changed = true;
        }
      }
    }
    if (changed) renderThreadDraft();
  }

  function bindInbox() {
    $('thread-read').addEventListener('click', markThreadRead);
    $('thread-close').addEventListener('click', closeThread);
    $('composer').addEventListener('submit', function (ev) { ev.preventDefault(); previewReply(); });
    $('reply-text').addEventListener('keydown', function (ev) {
      if (ev.key === 'Enter' && (ev.metaKey || ev.ctrlKey)) { ev.preventDefault(); previewReply(); }
    });
  }

  // ------------------------------------------------------- atendimento automático

  /*
   * The autoreply mode (ADR 0013): the global switch, its counters and the chats it is
   * looking after, each with a switch of its own. The pause lives in the daemon: the switches
   * call POST /auto/pause|resume and /auto/chats/:jid/pause|resume. The section only shows on
   * a daemon running with WA_AUTOREPLY_ENABLED=true.
   */
  var AUTO_FILTERS = { all: true, on: true, paused: true, takeover: true };
  var AUTO_FROM = { person: true, bot: true, you: true };
  var AUTO_STATES = { on: 'ok', waiting: 'info', takeover: 'warn', paused: 'warn' };

  var auto = { status: null, list: null, filter: 'all', busy: {} };

  function refreshAuto() {
    Promise.all([apiFetch('/auto'), apiFetch('/auto/chats')]).then(function (r) {
      auto.status = r[0] || null;
      auto.list = r[1] || null;
      renderAuto();
    }, function (err) {
      if (err && err.code === 'AUTOREPLY_DISABLED') {
        auto.status = null;
        renderAuto();
        return;
      }
      $('panel-auto').classList.add('stale');
    });
  }

  function autoBotOn(c) { return c.state === 'on' || c.state === 'waiting'; }

  function autoShown(c) {
    if (auto.filter === 'all') return true;
    if (auto.filter === 'on') return autoBotOn(c);
    return c.state === auto.filter;
  }

  /** Time left as "9h40" or "25 min". */
  function fmtLeft(ms) {
    var m = Math.max(1, Math.ceil(ms / 60000));
    if (m < 60) return m + ' min';
    return Math.floor(m / 60) + 'h' + String(m % 60).padStart(2, '0');
  }

  function fmtHourMin(ts) {
    return new Date(ts).toLocaleTimeString(LOCALE, { hour: '2-digit', minute: '2-digit' });
  }

  /** Today's time, or the day and time for an older moment. */
  function fmtWhen(ts) {
    return new Date(ts).toDateString() === new Date().toDateString() ? fmtHourMin(ts) : fmtDayTime(ts);
  }

  function autoName(c) { return c.name || maskPhone(c.phoneJid || c.chatJid); }

  function autoSwitch(on, label, disabled, withWord) {
    var b = el('button', 'ar-switch');
    b.type = 'button';
    b.setAttribute('role', 'switch');
    b.setAttribute('aria-checked', String(!!on));
    b.setAttribute('aria-label', label);
    b.disabled = !!disabled;
    var track = el('span', 'ar-track');
    track.setAttribute('aria-hidden', 'true');
    track.appendChild(el('span', 'ar-thumb'));
    b.appendChild(track);
    if (withWord) b.appendChild(el('span', 'ar-word', on ? t('auto.switchOn') : t('auto.switchOff')));
    return b;
  }

  function autoTag(from) { return el('span', 'ar-tag from-' + from, t('auto.from.' + from)); }

  function autoStateHint(c) {
    var now = Date.now();
    if (c.state === 'waiting') return t('auto.hint.waiting', { time: fmtWhen(c.consult.askedAt) });
    if (c.state === 'takeover') return t('auto.hint.takeover', { time: fmtLeft((c.pausedUntil || now) - now) });
    if (c.state === 'paused') return c.pausedUntil ? t('auto.hint.pausedUntil', { time: fmtWhen(c.pausedUntil) }) : t('auto.hint.paused');
    if (!c.last) return '';
    return t('auto.hint.' + c.last.from);
  }

  function autoRow(c, active, pauseMs) {
    var li = el('li', 'ar-row is-' + c.state);
    var name = autoName(c);

    var who = el('div', 'ar-who');
    var av = el('span', 'avatar', c.name ? initials(c.name) : '#');
    av.setAttribute('aria-hidden', 'true');
    who.appendChild(av);
    var id = el('div', 'ar-id');
    id.appendChild(el('span', 'ar-name', name));
    if (c.name) id.appendChild(el('span', 'ar-num', maskPhone(c.phoneJid || c.chatJid)));
    who.appendChild(id);
    li.appendChild(who);

    var msgs = el('ol', 'ar-msgs');
    msgs.setAttribute('aria-label', t('auto.messagesAria'));
    (c.messages || []).forEach(function (m) {
      var row = el('li', 'ar-msg from-' + m.from);
      row.appendChild(autoTag(m.from));
      var text = m.deleted ? t('inbox.deleted') : (m.text || (MEDIA_ICON[m.type] ? t('media.' + m.type) : '[' + m.type + ']'));
      row.appendChild(el('span', 'ar-text' + (m.deleted ? ' gone' : ''), text));
      msgs.appendChild(row);
    });
    li.appendChild(msgs);

    var st = el('div', 'ar-state');
    if (c.last) {
      var last = el('span', 'ar-last');
      last.appendChild(el('span', 'micro', t('auto.lastBy')));
      last.appendChild(document.createTextNode(' '));
      last.appendChild(el('b', '', t('auto.from.' + c.last.from)));
      last.appendChild(document.createTextNode(' '));
      last.appendChild(el('span', 'mono', relTime(c.last.ts)));
      st.appendChild(last);
    }
    st.appendChild(el('span', 'chip ' + AUTO_STATES[c.state], t('auto.state.' + c.state)));
    var hint = autoStateHint(c);
    if (hint) st.appendChild(el('span', 'ar-hint', hint));
    if (c.state === 'takeover' && c.pausedUntil && pauseMs) {
      var bar = el('div', 'bar warn');
      bar.setAttribute('aria-hidden', 'true');
      var fill = el('i');
      fill.style.width = Math.max(0, Math.min(100, (c.pausedUntil - Date.now()) / pauseMs * 100)) + '%';
      bar.appendChild(fill);
      st.appendChild(bar);
    }
    li.appendChild(st);

    var tg = el('div', 'ar-toggle');
    tg.appendChild(el('span', 'micro', t('auto.chatSwitch')));
    var sw = autoSwitch(autoBotOn(c), t('auto.switchAria', { name: name }), !active || auto.busy[c.chatJid], true);
    sw.addEventListener('click', function () { toggleAutoChat(c); });
    tg.appendChild(sw);
    li.appendChild(tg);
    return li;
  }

  function renderAuto() {
    var panel = $('panel-auto');
    var s = auto.status;
    panel.classList.toggle('hidden', !s || !s.enabled);
    if (!s || !s.enabled) return;
    panel.classList.remove('stale');
    var list = auto.list || { chats: [], counts: {}, consults: {} };
    var counts = list.counts || {};
    var consults = list.consults || {};
    var active = !!s.active;
    panel.classList.toggle('is-off', !active);

    var master = $('auto-master');
    master.setAttribute('aria-checked', String(active));
    master.disabled = !!auto.busy.master;
    var failures = s.pausedReason === 'send_failures';
    $('auto-master-state').textContent = active ? t('auto.on') : (failures ? t('auto.offFailures') : t('auto.off'));
    var hint;
    if (active) hint = s.changedAt ? t('auto.hint.onSince', { time: fmtWhen(s.changedAt) }) : t('auto.hint.on');
    else if (s.changedAt) hint = failures ? t('auto.hint.offFailures', { time: fmtWhen(s.changedAt) }) : t('auto.hint.off', { time: fmtWhen(s.changedAt) });
    else hint = t('auto.hint.offNever');
    $('auto-master-hint').textContent = hint;
    $('auto-off-note').classList.toggle('hidden', active);

    var c = s.counters || {};
    var l = s.limits || {};
    $('auto-sent').textContent = fmtInt(c.sentLastDay);
    $('auto-sent-limit').textContent = ' / ' + fmtInt(l.perDay);
    $('auto-sent-hint').textContent = t('auto.repliesHint', { n: fmtInt(c.sentLastHour), limit: fmtInt(l.perHour) });
    $('auto-conversations').textContent = fmtInt(list.conversationsLastDay);
    $('auto-consults').textContent = fmtInt(consults.lastDay);
    $('auto-consults-hint').textContent = tn('auto.consultsHint', consults.open || 0);
    $('auto-with-you').textContent = fmtInt((counts.paused || 0) + (counts.takeover || 0));

    var filterCounts = {
      all: counts.all || 0, on: (counts.on || 0) + (counts.waiting || 0),
      paused: counts.paused || 0, takeover: counts.takeover || 0
    };
    var seg = $('auto-filters');
    clear(seg);
    Object.keys(AUTO_FILTERS).forEach(function (f) {
      var b = el('button', '', t('auto.filter.' + f) + ' ');
      b.type = 'button';
      b.setAttribute('aria-pressed', String(auto.filter === f));
      b.appendChild(el('span', 'n', fmtInt(filterCounts[f])));
      b.addEventListener('click', function () { auto.filter = f; renderAuto(); });
      seg.appendChild(b);
    });

    var ul = $('auto-list');
    clear(ul);
    var shown = (list.chats || []).filter(autoShown);
    shown.forEach(function (chat) { ul.appendChild(autoRow(chat, active, l.takeoverPauseMs)); });
    var empty = $('auto-empty');
    empty.textContent = auto.filter === 'all' ? t('auto.emptyAll') : t('auto.empty');
    empty.classList.toggle('hidden', shown.length > 0);
    $('auto-truncated').textContent = list.truncated ? t('auto.truncated', { n: fmtInt((list.chats || []).length) }) : '';
    $('auto-truncated').classList.toggle('hidden', !list.truncated);
  }

  function renderAutoLegend() {
    var legend = $('auto-legend');
    clear(legend);
    Object.keys(AUTO_FROM).forEach(function (from, i) {
      if (i) legend.appendChild(document.createTextNode(' · '));
      legend.appendChild(autoTag(from));
      legend.appendChild(document.createTextNode(' ' + t('auto.legend.' + from)));
    });
  }

  function setAutoMaster(on) {
    auto.busy.master = true;
    renderAuto();
    apiFetch(on ? '/auto/resume' : '/auto/pause', { method: 'POST' }).then(function (st) {
      auto.status = st || auto.status;
      toast(on ? t('auto.toast.on') : t('auto.toast.off'));
    }, function (err) {
      toast(t('auto.toast.failed', { msg: err.message }));
    }).then(function () {
      auto.busy.master = false;
      refreshAuto();
    });
  }

  function toggleAutoChat(c) {
    var jid = c.chatJid;
    if (auto.busy[jid]) return;
    var name = autoName(c);
    var pausing = autoBotOn(c);
    var wasTakeover = c.state === 'takeover';
    auto.busy[jid] = true;
    renderAuto();
    apiFetch('/auto/chats/' + encodeURIComponent(jid) + (pausing ? '/pause' : '/resume'), { method: 'POST' }).then(function () {
      if (pausing) toast(t('auto.toast.chatPaused', { name: name }));
      else toast(wasTakeover ? t('auto.toast.takeoverResumed', { name: name }) : t('auto.toast.chatResumed', { name: name }));
    }, function (err) {
      toast(t('auto.toast.failed', { msg: err.message }));
    }).then(function () {
      delete auto.busy[jid];
      refreshAuto();
    });
  }

  function bindAuto() {
    renderAutoLegend();
    var dialog = $('auto-confirm');
    $('auto-master').addEventListener('click', function () {
      if (!auto.status || auto.busy.master) return;
      if (auto.status.active) {
        dialog.showModal();
        $('auto-keep').focus();
      } else {
        setAutoMaster(true);
      }
    });
    $('auto-keep').addEventListener('click', function () { dialog.close(); });
    $('auto-off').addEventListener('click', function () {
      dialog.close();
      setAutoMaster(false);
    });
  }

  // -------------------------------------------------------------------- kpis

  function sparkline(series, alarm) {
    var w = 120, h = 28;
    var s = svgEl('svg', { class: 'spark', viewBox: '0 0 ' + w + ' ' + h, preserveAspectRatio: 'none', 'aria-hidden': 'true' });
    // Série sem nenhum valor não desenha nada: uma linha reta no chão parece dado.
    if (!series || series.length < 2 || !series.some(function (v) { return v > 0; })) return s;
    var max = Math.max.apply(null, series.concat([1]));
    var pts = series.map(function (v, i) {
      return (i / (series.length - 1) * w).toFixed(1) + ',' + (h - 2 - v / max * (h - 4)).toFixed(1);
    });
    s.appendChild(svgEl('polygon', { class: 'area', points: '0,' + h + ' ' + pts.join(' ') + ' ' + w + ',' + h }));
    s.appendChild(svgEl('polyline', { points: pts.join(' ') }));
    return s;
  }

  function delta(cur, prev) {
    var vs = windowText().vs;
    if (!cur && !prev) return null;
    if (!prev) return { text: '+' + fmtInt(cur) + ' ' + vs, dir: 'up' };
    var p = Math.round((cur - prev) / prev * 100);
    return { text: (p > 0 ? '+' : '') + p + '% ' + vs, dir: p > 0 ? 'up' : (p < 0 ? 'down' : '') };
  }

  function renderKpis(summary) {
    summary = summary || {};
    var tot = summary.totals || {};
    var p = summary.previousTotals || {};
    var tl = summary.timeline || [];
    var series = function (k) { return tl.map(function (b) { return b[k] || 0; }); };
    var defs = [
      { label: t('kpi.calls'), value: tot.calls, series: series('calls'), delta: delta(tot.calls || 0, p.calls || 0) },
      tot.errors
        ? { label: t('kpi.errors'), value: tot.errors, series: series('errors'), alarm: true, note: t('kpi.errorsShare', { pct: pct(tot.errors, tot.calls) }), onOpen: showErrorCalls }
        : { label: t('kpi.errors'), value: 0, series: [], calm: t('kpi.errorsNone') },
      { label: t('kpi.sends'), value: tot.sends, series: series('sends'), delta: delta(tot.sends || 0, p.sends || 0) },
      tot.blocked
        ? { label: t('kpi.blocked'), value: tot.blocked, series: [], note: t('kpi.blockedNote') }
        : { label: t('kpi.blocked'), value: 0, series: [], calm: t('kpi.blockedNone') },
      { label: t('kpi.media'), value: tot.mediaProcessed, series: [], note: t('kpi.reads', { n: fmtInt(tot.messagesRead) }) }
    ];
    var box = $('kpis');
    clear(box);
    defs.forEach(function (k) {
      var c = el('div', 'card kpi' + (k.alarm ? ' alarm' : ''));
      c.appendChild(el('span', 'micro', k.label));
      c.appendChild(el('span', 'value', fmtInt(k.value)));
      c.appendChild(sparkline(k.series, k.alarm));
      var f = el('div', 'foot');
      if (k.calm) {
        var calm = el('span', 'calm');
        calm.appendChild(icon('i-check'));
        calm.appendChild(document.createTextNode(k.calm));
        f.appendChild(calm);
      }
      if (k.delta) f.appendChild(el('span', 'delta ' + k.delta.dir, k.delta.text));
      if (k.note) f.appendChild(el('span', '', k.note));
      c.appendChild(f);
      if (k.onOpen) {
        c.classList.add('clickable');
        c.tabIndex = 0;
        c.setAttribute('role', 'button');
        c.setAttribute('aria-label', t('kpi.errorsOpen'));
        c.addEventListener('click', k.onOpen);
        c.addEventListener('keydown', function (ev) {
          if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); k.onOpen(); }
        });
      }
      box.appendChild(c);
    });
  }

  function showErrorCalls() {
    if (!state.callsErrorsOnly) setCallsErrorsOnly(true);
    $('panel-calls').scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  // ---------------------------------------------------------------- gráfico

  function bucketLabel(ts) {
    var d = new Date(ts);
    if (state.windowMs <= 3600000) return d.toLocaleTimeString(LOCALE, { hour: '2-digit', minute: '2-digit' });
    if (state.windowMs <= 86400000) return String(d.getHours()).padStart(2, '0') + 'h';
    return d.toLocaleDateString(LOCALE, { day: '2-digit', month: '2-digit' });
  }

  function renderChart(summary, gate) {
    var tl = (summary && summary.timeline) || [];
    var box = $('chart');
    clear(box);
    var text = windowText();
    $('chart-sub').textContent = t('chart.sub', text);
    var active = tl.some(function (b) { return b.calls || b.sends; });
    setEmpty('panel-chart', !active);
    if (!active) return;

    var hourly = state.windowMs === 86400000;
    var limit = (gate && gate.sendsPerHour) || 10;
    $('legend-limit').classList.toggle('hidden', !hourly);

    var W = 1000, top = 10, h1 = 150, gap = 28, h2 = 60, axisH = 22;
    var H = top + h1 + gap + h2 + axisH;
    var s = svgEl('svg', { viewBox: '0 0 ' + W + ' ' + H, role: 'img', 'aria-label': t('chart.aria', text) });
    var maxC = Math.max.apply(null, tl.map(function (b) { return b.calls; }).concat([1]));
    var step = maxC <= 10 ? 5 : maxC <= 50 ? 10 : maxC <= 200 ? 50 : Math.pow(10, Math.floor(Math.log10(maxC)));
    var ceilC = Math.ceil(maxC / step) * step;
    var maxS = Math.max.apply(null, tl.map(function (b) { return b.sends; }).concat([hourly ? limit : 1]));

    [0, 0.5, 1].forEach(function (f) {
      var y = top + h1 - f * h1;
      s.appendChild(svgEl('line', { class: 'gridline', x1: 40, x2: W, y1: y, y2: y }));
      var lbl = svgEl('text', { class: 'axis', x: 0, y: y + 4 });
      lbl.textContent = String(Math.round(ceilC * f));
      s.appendChild(lbl);
    });
    var y2base = top + h1 + gap + h2;
    s.appendChild(svgEl('line', { class: 'gridline', x1: 40, x2: W, y1: y2base, y2: y2base }));
    var zero = svgEl('text', { class: 'axis', x: 0, y: y2base + 4 });
    zero.textContent = '0';
    s.appendChild(zero);
    var lbl2 = svgEl('text', { class: 'axis', x: 44, y: top + h1 + 18 });
    lbl2.textContent = t('chart.sendsAxis');
    s.appendChild(lbl2);
    if (hourly) {
      var limY = y2base - limit / maxS * h2;
      s.appendChild(svgEl('line', { class: 'limit', x1: 40, x2: W, y1: limY, y2: limY }));
      var limLbl = svgEl('text', { class: 'axis', x: 0, y: limY + 4 });
      limLbl.textContent = String(limit);
      s.appendChild(limLbl);
    }

    var colW = (W - 44) / tl.length;
    var every = Math.max(1, Math.ceil(tl.length / 9));
    var tip = el('div', 'tip');
    tl.forEach(function (b, i) {
      var x = 44 + i * colW;
      var g = svgEl('g', { class: 'col' });
      g.appendChild(svgEl('rect', { class: 'hot', x: x, y: top, width: colW, height: H - top - axisH }));
      var bw = Math.max(2, colW * 0.56);
      var bx = x + (colW - bw) / 2;
      var errH = (b.errors || 0) / ceilC * h1;
      var okH = Math.max(0, b.calls - (b.errors || 0)) / ceilC * h1;
      if (b.calls) {
        g.appendChild(svgEl('rect', { class: 'b-ok', x: bx, y: top + h1 - okH - errH, width: bw, height: Math.max(okH, b.errors ? 0 : 1), rx: 2 }));
        if (b.errors) g.appendChild(svgEl('rect', { class: 'b-err', x: bx, y: top + h1 - errH - okH, width: bw, height: Math.max(errH, 3), rx: 2 }));
      }
      if (b.sends) {
        var sh = b.sends / maxS * h2;
        g.appendChild(svgEl('rect', { class: 'b-send', x: bx, y: y2base - sh, width: bw, height: sh, rx: 2 }));
      }
      if (i % every === 0) {
        var lt = svgEl('text', { class: 'axis', x: x + colW / 2, y: H - 4, 'text-anchor': 'middle' });
        lt.textContent = bucketLabel(b.bucketTs);
        s.appendChild(lt);
      }
      g.addEventListener('mousemove', function (ev) {
        clear(tip);
        tip.appendChild(el('div', 'micro', bucketLabel(b.bucketTs)));
        [[t('chart.calls'), fmtInt(b.calls)], [t('chart.errors'), fmtInt(b.errors || 0)], [t('chart.sends'), hourly ? t('chart.sendsOf', { n: fmtInt(b.sends), limit: limit }) : fmtInt(b.sends)]].forEach(function (r) {
          var row = el('div', 'row');
          row.appendChild(el('span', '', r[0]));
          row.appendChild(el('b', '', r[1]));
          tip.appendChild(row);
        });
        var rect = box.getBoundingClientRect();
        var left = ev.clientX - rect.left + 14;
        if (left > rect.width - 170) left = ev.clientX - rect.left - 170;
        tip.style.left = left + 'px';
        tip.style.top = (ev.clientY - rect.top - 10) + 'px';
        tip.classList.add('on');
      });
      g.addEventListener('mouseleave', function () { tip.classList.remove('on'); });
      s.appendChild(g);
    });
    box.appendChild(s);
    box.appendChild(tip);
  }

  // ------------------------------------------------------- agentes e tools

  function renderAgents(summary) {
    var agents = ((summary && summary.byAgent) || []).filter(function (a) { return a.agent !== AGENT || a.calls > 0; });
    var box = $('agents');
    clear(box);
    setEmpty('panel-agents', agents.length === 0);
    var max = Math.max.apply(null, agents.map(function (a) { return a.calls; }).concat([1]));
    agents.forEach(function (a) {
      var row = el('div', 'agent');
      var nm = el('div', 'nm');
      var recent = a.lastCallAt && Date.now() - a.lastCallAt < 10 * 60000;
      nm.appendChild(el('span', 'st' + (recent ? ' active' : '')));
      nm.appendChild(el('span', '', a.agent));
      if (a.lastCallAt) nm.appendChild(el('span', 'seen', t('agents.seen', { when: relTime(a.lastCallAt) })));
      row.appendChild(nm);
      var st = el('div', 'stats');
      [[t('agents.calls'), fmtInt(a.calls)], [t('agents.errors'), pct(a.errors, a.calls)], [t('agents.sends'), fmtInt(a.sends)], ['p95', fmtMs(a.p95Ms)]].forEach(function (pair) {
        var sp = el('span', '', pair[0] + ' ');
        sp.appendChild(el('b', '', pair[1]));
        st.appendChild(sp);
      });
      row.appendChild(st);
      var bar = el('div', 'bar');
      var f = el('i');
      f.style.width = (a.calls / max * 100) + '%';
      bar.appendChild(f);
      row.appendChild(bar);
      box.appendChild(row);
    });
  }

  function renderTools(summary) {
    var tools = (summary && summary.byTool) || [];
    var tb = document.querySelector('#tools tbody');
    clear(tb);
    setEmpty('panel-tools', tools.length === 0);
    var max = Math.max.apply(null, tools.map(function (tool) { return tool.calls; }).concat([1]));
    tools.forEach(function (tool) {
      var tr = el('tr');
      tr.appendChild(el('td', 'mono', tool.tool));
      var td = el('td');
      var sh = el('div', 'share');
      var bar = el('div', 'bar');
      var f = el('i');
      f.style.width = (tool.calls / max * 100) + '%';
      bar.appendChild(f);
      sh.appendChild(bar);
      td.appendChild(sh);
      tr.appendChild(td);
      tr.appendChild(el('td', 'r num', fmtInt(tool.calls)));
      tr.appendChild(el('td', 'r num' + (tool.errors ? ' err-num' : ''), fmtInt(tool.errors)));
      tr.appendChild(el('td', 'r num', fmtMs(tool.p95Ms)));
      tb.appendChild(tr);
    });
  }

  // -------------------------------------------------------------- auditoria

  var AUDIT = {
    'draft.created': ['i-draft', ''],
    'draft.expired': ['i-draft', ''],
    'send.confirmed': ['i-send', 'info'],
    'send.completed': ['i-check', 'ok'],
    'send.cancelled': ['i-x', 'err'],
    'send.failed': ['i-x', 'err'],
    'send.blocked': ['i-ban', 'block'],
    'message.edited': ['i-draft', 'info'],
    'message.deleted': ['i-x', 'info'],
    'media.materialized': ['i-media', 'info'],
    'session.paired': ['i-link', 'ok'],
    'session.lost': ['i-unlink', 'err'],
    'alias.set': ['i-tag', ''],
    'profile.changed': ['i-tag', 'info'],
    'chat.organized': ['i-tag', ''],
    'chat.labeled': ['i-tag', ''],
    'autoreply.stage': ['i-tag', 'info'],
    'autoreply.reacted': ['i-check', 'ok']
  };

  function renderAudit(events) {
    var ul = $('audit');
    clear(ul);
    setEmpty('panel-audit', !events.length);
    events.forEach(function (ev) {
      var def = AUDIT[ev.action] || ['i-info', ''];
      var label = AUDIT[ev.action] ? t('audit.' + ev.action) : ev.action;
      if (ev.action === 'send.cancelled' && ev.detail && ev.detail.stage === 'draft') label = t('audit.draft.discarded');
      var cls = ev.outcome === 'error' && def[1] !== 'block' ? 'err' : def[1];
      var li = el('li');
      var ico = el('span', 'ico ' + cls);
      ico.appendChild(icon(def[0]));
      li.appendChild(ico);
      var mid = el('div');
      mid.style.minWidth = '0';
      mid.appendChild(el('div', 't1', ev.outcome && ev.outcome !== 'ok'
        ? t('audit.outcome', { label: label, outcome: t(ev.outcome === 'denied' ? 'status.denied' : 'status.error') })
        : label));
      var bits = [];
      if (ev.chatJid) bits.push(maskPhone(ev.chatJid));
      if (ev.detail && typeof ev.detail === 'object') {
        var note = ev.detail.reason || ev.detail.note || ev.detail.message || ev.detail.alias ||
          (ev.action === 'autoreply.stage' || ev.action === 'chat.organized' ? ev.detail.stage || ev.detail.action : '') ||
          (ev.action === 'autoreply.reacted' ? ev.detail.emoji : '');
        if (note) bits.push(String(note));
      }
      mid.appendChild(el('div', 't2', bits.join(' · ') || '-'));
      li.appendChild(mid);
      var when = el('div', 'when');
      when.appendChild(el('div', '', ev.agent || '-'));
      when.appendChild(el('div', '', relTime(ev.ts)));
      li.appendChild(when);
      ul.appendChild(li);
    });
  }

  // ------------------------------------------------------- chamadas recentes

  var STATUSES = { ok: true, error: true, denied: true };

  function renderCalls(calls) {
    var tb = document.querySelector('#calls tbody');
    clear(tb);
    setEmpty('panel-calls', !calls.length);
    var range = windowText().range;
    $('calls-sub').textContent = state.callsErrorsOnly ? t('calls.subErrors', { range: range }) : t('calls.sub');
    $('calls-empty').textContent = state.callsErrorsOnly ? t('calls.emptyErrors', { range: range }) : t('calls.empty');
    calls.forEach(function (c) {
      var hasDetail = !!c.error;
      var tr = el('tr', hasDetail ? 'expandable' : '');
      tr.appendChild(el('td', 'num', fmtClock(c.ts)));
      tr.appendChild(el('td', '', c.agent));
      tr.appendChild(el('td', 'mono', c.tool));
      tr.appendChild(el('td', 'r num', fmtMs(c.durationMs)));
      var st = el('td');
      var pill = el('span', 'pill ' + c.status);
      if (c.status === 'ok') pill.appendChild(icon('i-check'));
      pill.appendChild(document.createTextNode(STATUSES[c.status] ? t('status.' + c.status) : c.status));
      st.appendChild(pill);
      if (hasDetail) st.appendChild(icon('i-chev', 'chev'));
      tr.appendChild(st);
      tb.appendChild(tr);
      if (!hasDetail) return;

      var key = c.traceId + c.ts;
      var det = el('tr', 'detail');
      det.hidden = !state.expandedCalls[key];
      tr.tabIndex = 0;
      tr.setAttribute('aria-expanded', String(!det.hidden));
      var td = el('td');
      td.colSpan = 5;
      var grid = el('div', 'detail-grid');
      grid.appendChild(el('span', 'micro', t('calls.error')));
      var msg = el('span', 'mono', c.error);
      msg.style.gridColumn = 'span 2';
      grid.appendChild(msg);
      grid.appendChild(el('span', 'micro', 'traceId'));
      grid.appendChild(el('span', 'mono', c.traceId));
      var cp = el('button', 'btn sm');
      cp.appendChild(icon('i-copy'));
      cp.appendChild(document.createTextNode(t('calls.copySearch')));
      cp.addEventListener('click', function (ev) {
        ev.stopPropagation();
        copyText("jq 'select(.traceId == \"" + c.traceId + "\")' ~/.whats-bridge/logs/daemon.log", t('calls.copied'));
      });
      grid.appendChild(cp);
      td.appendChild(grid);
      det.appendChild(td);
      tb.appendChild(det);
      var toggle = function () {
        det.hidden = !det.hidden;
        state.expandedCalls[key] = !det.hidden;
        tr.setAttribute('aria-expanded', String(!det.hidden));
      };
      tr.addEventListener('click', toggle);
      tr.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); toggle(); }
      });
    });
  }

  // ------------------------------------------------------------------ saúde

  function renderHealth(st) {
    var box = $('health');
    clear(box);
    if (!st || !st.version) return;
    var r = st.retention || {};
    var days = function (n) { return n ? n + 'd' : t('health.never'); };
    var last = r.last;
    var lastText = last
      ? t('health.cleanupValue', { when: relTime(last.at), files: fmtInt(last.result.mediaFiles), messages: fmtInt(last.result.messages) })
      : t('health.cleanupNone');
    var q = st.mediaQueue || { running: 0, queued: 0, max: 0 };
    var items = [
      [t('health.version'), t('health.versionValue', { version: st.version, when: fmtDayTime(st.startedAt) }), 'ok'],
      [t('health.db'), 'schema ' + st.schemaVersion + ' · ' + fmtBytes(st.dbBytes), 'ok'],
      [t('health.media'), t('health.mediaValue', { bytes: fmtBytes(st.media && st.media.bytes), files: fmtInt(st.media && st.media.files) }), 'ok'],
      [t('health.service'), st.service || 'script (whats-bridge start)', st.service ? 'ok' : 'off'],
      ['Go', st.go + ' · pid ' + st.pid, 'ok'],
      [t('health.retention'), t('health.retentionValue', { messages: days(r.messagesDays), media: days(r.mediaDays), metrics: days(r.metricsDays) }), 'ok'],
      [t('health.cleanup'), lastText, last ? 'ok' : 'off'],
      [t('health.history'), st.historyDays ? t('health.historyValue', { n: st.historyDays }) : t('health.historyOff'), st.historyDays ? 'ok' : 'off'],
      [t('health.queue'), t('health.queueValue', { running: q.running, queued: q.queued, max: q.max }), q.queued ? 'warn' : 'ok'],
      ['Streams /events', tn('health.streams', st.eventStreams), 'ok'],
      [t('health.transcription'), st.whisperModel && st.whisperModel.present ? st.whisperModel.name : t('health.modelMissing'), st.whisperModel && st.whisperModel.present ? 'ok' : 'warn'],
      [t('health.permissions'), t(st.stateDirMode === '700' ? 'health.stateDir' : 'health.stateDirBad', { mode: st.stateDirMode || '?' }), st.stateDirMode === '700' ? 'ok' : 'warn']
    ];
    items.forEach(function (it) {
      var d = el('div');
      d.appendChild(el('span', 'micro', it[0]));
      var v = el('span', 'v');
      v.appendChild(el('span', 'dot' + (it[2] === 'ok' ? '' : ' ' + it[2])));
      v.appendChild(document.createTextNode(it[1]));
      d.appendChild(v);
      box.appendChild(d);
    });
  }

  // ------------------------------------------------------------------ busca

  var search = { seq: 0, timer: null, selected: 0 };

  function openPalette() {
    closeAccountMenu(false);
    var p = $('palette');
    p.classList.add('open');
    p.setAttribute('aria-hidden', 'false');
    $('q').focus();
    $('q').select();
    runSearch();
  }

  function closePalette() {
    var p = $('palette');
    p.classList.remove('open');
    p.setAttribute('aria-hidden', 'true');
    $('open-search').focus();
  }

  function infoResult(text) {
    var ul = $('results');
    clear(ul);
    ul.appendChild(el('li', 'info', text));
  }

  function runSearch() {
    var q = $('q').value.trim();
    clearTimeout(search.timer);
    if (q.length < 2) { infoResult(t('search.hint')); return; }
    search.timer = setTimeout(function () {
      var seq = ++search.seq;
      apiFetch('/search?q=' + encodeURIComponent(q) + '&limit=20').then(function (res) {
        if (seq !== search.seq) return;
        renderResults((res && res.hits) || []);
      }, function (err) {
        if (seq !== search.seq) return;
        infoResult(err && err.http ? t('search.failed', { msg: err.message }) : t('daemon.downDot'));
      });
    }, 180);
  }

  /** Converte o trecho do FTS ("... «termo» ...") em texto com <mark>, sem innerHTML. */
  function snippetNode(snippet) {
    var frag = document.createDocumentFragment();
    String(snippet || '').split(/«|»/).forEach(function (part, i) {
      if (!part) return;
      frag.appendChild(i % 2 ? el('mark', '', part) : document.createTextNode(part));
    });
    return frag;
  }

  function renderResults(hits) {
    var ul = $('results');
    clear(ul);
    search.selected = 0;
    if (!hits.length) { infoResult(t('search.none')); return; }
    hits.forEach(function (h, i) {
      var m = h.message || {};
      var li = el('li');
      li.setAttribute('role', 'option');
      li.setAttribute('aria-selected', String(i === 0));
      var r1 = el('div', 'r1');
      r1.appendChild(el('span', 'chat', chatLabel(m.chatJid, h.chatName)));
      var sender = m.fromMe ? t('search.you') : (isGroup(m.chatJid) ? m.senderName : '');
      if (sender) r1.appendChild(el('span', 'sender', sender));
      r1.appendChild(el('span', 'chip' + (h.source === 'transcript' ? ' ok' : ''), h.source === 'transcript' ? t('search.transcript') : t('search.text')));
      r1.appendChild(el('time', '', fmtDayTime(m.ts)));
      li.appendChild(r1);
      var sn = el('div', 'snip');
      sn.appendChild(snippetNode(h.snippet));
      li.appendChild(sn);
      ul.appendChild(li);
    });
  }

  function moveSelection(dir) {
    var items = $('results').querySelectorAll('[role=option]');
    if (!items.length) return;
    items[search.selected].setAttribute('aria-selected', 'false');
    search.selected = (search.selected + dir + items.length) % items.length;
    items[search.selected].setAttribute('aria-selected', 'true');
    items[search.selected].scrollIntoView({ block: 'nearest' });
  }

  // ------------------------------------------------------------------ tick

  function tick() {
    var label;
    if (state.paused) label = t('live.paused');
    else if (state.offline) label = t('live.offline');
    else if (!state.lastUpdated) label = t('live.connecting');
    else {
      var s = Math.floor((Date.now() - state.lastUpdated) / 1000);
      label = s < 3 ? t('live.now') : t('live.ago', { n: s });
    }
    $('updated').textContent = label;
    $('live').dataset.paused = String(state.paused);
    $('retry').textContent = Math.max(0, Math.ceil((state.nextRefreshAt - Date.now()) / 1000)) + 's';
    updateCountdowns();
    Array.prototype.forEach.call(document.querySelectorAll('time[data-ts]'), function (node) {
      node.textContent = relTime(Number(node.dataset.ts));
    });
    if (state.qrSeenAt) {
      var left = 1 - (Date.now() - state.qrSeenAt) / QR_LIFETIME_MS;
      $('qr-bar').style.width = Math.max(0, left * 100) + '%';
    }
  }

  var refreshTimer = null;
  function scheduleRefresh() {
    clearInterval(refreshTimer);
    refreshTimer = setInterval(function () { if (!state.paused) refreshAll(); }, REFRESH_MS);
  }

  // ------------------------------------------------------------------- init

  function bindEvents() {
    bindAccountMenu();
    $('token-submit').addEventListener('click', submitToken);
    $('token-input').addEventListener('keydown', function (e) { if (e.key === 'Enter') submitToken(); });
    $('change-token').addEventListener('click', function () { showAuthScreen(null); });

    $('pause').addEventListener('click', function () {
      state.paused = !state.paused;
      this.setAttribute('aria-pressed', String(state.paused));
      this.setAttribute('aria-label', state.paused ? t('top.resume') : t('top.pause'));
      this.querySelector('use').setAttribute('href', state.paused ? '#i-play' : '#i-pause');
      if (state.paused) stopEvents(); else refreshAll();
      tick();
    });

    $('window-seg').addEventListener('click', function (ev) {
      var b = ev.target.closest('button');
      if (!b) return;
      Array.prototype.forEach.call(this.children, function (x) { x.setAttribute('aria-pressed', String(x === b)); });
      state.windowMs = parseInt(b.getAttribute('data-window'), 10);
      refreshAll();
    });

    $('retry-now').addEventListener('click', refreshAll);

    $('calls-errors').addEventListener('click', function () {
      setCallsErrorsOnly(!state.callsErrorsOnly);
    });
    $('calls-more').addEventListener('click', function () {
      var more = state.callsLimit === 8;
      state.callsLimit = more ? 100 : 8;
      this.textContent = more ? t('list.less') : t('calls.more');
      this.setAttribute('aria-expanded', String(more));
      refreshAll();
    });
    $('audit-more').addEventListener('click', function () {
      var more = state.auditLimit === 8;
      state.auditLimit = more ? 50 : 8;
      this.textContent = more ? t('list.less') : t('audit.more');
      this.setAttribute('aria-expanded', String(more));
      refreshAll();
    });

    var repair = $('confirm-repair');
    $('repair').addEventListener('click', function () { repair.showModal(); });
    $('repair-cancel').addEventListener('click', function () { repair.close(); });
    $('repair-ok').addEventListener('click', function () {
      repair.close();
      apiFetch('/session/pair', { method: 'POST' }).then(function () {
        toast(t('repair.done'));
        setTimeout(refreshAll, 1500);
      }, function (err) { toast(t('repair.failed', { msg: err.message })); });
    });

    var logs = $('logs-dialog');
    $('show-logs').addEventListener('click', function () { logs.showModal(); });
    $('logs-close').addEventListener('click', function () { logs.close(); });
    $('logs-copy').addEventListener('click', function () { copyText('whats-bridge logs', t('logs.copied')); });

    bindInbox();
    bindAuto();

    $('open-search').addEventListener('click', openPalette);
    $('q').addEventListener('input', runSearch);
    $('palette').addEventListener('click', function (ev) { if (ev.target === $('palette')) closePalette(); });
    document.addEventListener('keydown', function (ev) {
      var open = $('palette').classList.contains('open');
      var typing = /^(INPUT|TEXTAREA)$/.test((document.activeElement || {}).tagName || '');
      if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === 'k') { ev.preventDefault(); if ($('app').classList.contains('hidden')) return; openPalette(); return; }
      if (ev.key === '/' && !open && !typing && !$('app').classList.contains('hidden')) { ev.preventDefault(); openPalette(); return; }
      if (!open) return;
      if (ev.key === 'Escape') { ev.preventDefault(); closePalette(); }
      if (ev.key === 'ArrowDown') { ev.preventDefault(); moveSelection(1); }
      if (ev.key === 'ArrowUp') { ev.preventDefault(); moveSelection(-1); }
    });
  }

  function submitToken() {
    var v = $('token-input').value.trim();
    if (!v) {
      $('auth-error').textContent = t('auth.missing');
      $('auth-error').classList.remove('hidden');
      return;
    }
    setToken(v);
    showApp();
    refreshAll();
  }

  function init() {
    bindEvents();
    if (MOCK) $('mock-badge').classList.remove('hidden');
    loadIdentity();

    // `whats-bridge open` abre o painel com `#token=...`: o fragmento nunca vai ao servidor,
    // e sai da barra de endereço logo depois de guardado, para não ficar à vista.
    var hashToken = /(?:^#|&)token=([^&]+)/.exec(location.hash);
    if (hashToken) {
      setToken(decodeURIComponent(hashToken[1]));
      try { history.replaceState(null, '', location.pathname + location.search); } catch (e) { /* ignora */ }
    }

    if (MOCK || getToken()) {
      showApp();
      refreshAll();
    } else {
      showAuthScreen(null);
    }
    scheduleRefresh();
    setInterval(tick, 1000);
  }

  /** In mock mode, loads mock-data.js first; when it is missing (served by the daemon), runs without mock. */
  function start() {
    if (!MOCK || window.WA_MOCK) { init(); return; }
    var script = document.createElement('script');
    script.src = 'mock-data.js';
    script.onload = init;
    script.onerror = function () { MOCK = null; init(); };
    document.head.appendChild(script);
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', start);
  else start();
})();

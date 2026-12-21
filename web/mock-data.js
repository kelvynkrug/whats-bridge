/**
 * Dados de exemplo do modo mock do painel (?mock=1, ?mock=empty, ?mock=error,
 * ?mock=pairing, ?mock=close). Só entra em cena com o parâmetro na URL, e nada aqui é
 * dado real: nomes e números são fictícios.
 */
(function () {
  'use strict';

  var NOW = Date.now();
  var MIN = 60000;
  var HOUR = 3600000;
  var DAY = 86400000;
  var qs = new URLSearchParams(location.search);

  var seed = 7;
  function rnd() {
    seed = (seed * 9301 + 49297) % 233280;
    return seed / 233280;
  }
  function pick(list) { return list[Math.floor(rnd() * list.length)]; }

  /** QR falso, só para exercitar a tela de pareamento (não pareia nada). */
  function fakeQrDataUrl(variant) {
    var size = 29;
    var rects = '';
    var s = 11 + variant;
    function r() { s = (s * 9301 + 49297) % 233280; return s / 233280; }
    function finder(x, y) {
      rects += '<rect x="' + x + '" y="' + y + '" width="7" height="7" fill="#000"/>' +
        '<rect x="' + (x + 1) + '" y="' + (y + 1) + '" width="5" height="5" fill="#fff"/>' +
        '<rect x="' + (x + 2) + '" y="' + (y + 2) + '" width="3" height="3" fill="#000"/>';
    }
    for (var y = 0; y < size; y++) {
      for (var x = 0; x < size; x++) {
        var inFinder = (x < 8 && y < 8) || (x > size - 9 && y < 8) || (x < 8 && y > size - 9);
        if (!inFinder && r() > 0.52) rects += '<rect x="' + x + '" y="' + y + '" width="1" height="1" fill="#000"/>';
      }
    }
    finder(0, 0); finder(size - 7, 0); finder(0, size - 7);
    var svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ' + size + ' ' + size + '" shape-rendering="crispEdges">' +
      '<rect width="' + size + '" height="' + size + '" fill="#fff"/>' + rects + '</svg>';
    return 'data:image/svg+xml;base64,' + btoa(svg);
  }

  var ME = { jid: '5551999990000@s.whatsapp.net', name: 'Você' };
  var AGENTS = ['claude-code', 'codex', 'opencode'];
  var TOOLS = [
    ['wa_read_messages', 0.30, 320], ['wa_search', 0.16, 45], ['wa_list_chats', 0.14, 90],
    ['wa_media', 0.08, 4800], ['wa_resolve_contact', 0.08, 80], ['wa_send_text', 0.07, 2200],
    ['wa_group_participants', 0.05, 140], ['wa_mark_read', 0.04, 70], ['wa_session_status', 0.04, 9],
    ['wa_react', 0.02, 60], ['wa_usage', 0.02, 40]
  ];
  var CHATS = [
    { jid: '5551988887777@s.whatsapp.net', name: 'Ana' },
    { jid: '5551977776666@s.whatsapp.net', name: 'Rogério Exemplo' },
    { jid: '5551966665555@s.whatsapp.net', name: 'Paula Exemplo' },
    { jid: '120363000000000001@g.us', name: 'Grupo da corrida' },
    { jid: '120363000000000002@g.us', name: 'Clube do livro' },
    { jid: '5551955554444@s.whatsapp.net', name: 'Mãe' }
  ];

  // ------------------------------------------------------------- métricas

  function bucketMs(windowMs) {
    if (windowMs <= 2 * HOUR) return 5 * MIN;
    if (windowMs <= 2 * DAY) return HOUR;
    return DAY;
  }

  function summaryFor(windowMs, empty) {
    seed = 7;
    var size = bucketMs(windowMs);
    var start = Math.floor((NOW - windowMs) / size) * size;
    var timeline = [];
    var scale = windowMs <= HOUR ? 0.15 : windowMs <= DAY ? 1 : 7;
    for (var ts = start; ts <= NOW; ts += size) {
      var hour = new Date(ts).getHours();
      var awake = windowMs > DAY || (hour >= 8 && hour <= 23);
      var calls = empty || !awake ? 0 : Math.round((20 + rnd() * 70) * scale);
      var errors = calls && rnd() > 0.7 ? Math.max(1, Math.round(calls * 0.03)) : 0;
      var sends = calls && rnd() > 0.35 ? Math.max(1, Math.round((rnd() * 6) * Math.max(scale / 3, 0.3))) : 0;
      timeline.push({ bucketTs: ts, calls: calls, errors: errors, sends: sends });
    }
    var sum = function (k) { return timeline.reduce(function (a, b) { return a + b[k]; }, 0); };
    var totals = {
      calls: sum('calls'), errors: sum('errors'), sends: sum('sends'),
      cancels: empty ? 0 : 2, blocked: empty ? 0 : 1, mediaProcessed: empty ? 0 : Math.round(sum('calls') * 0.03),
      messagesRead: empty ? 0 : Math.round(sum('calls') * 0.3)
    };
    var previousTotals = {
      calls: Math.round(totals.calls * 0.88), errors: totals.errors + 2, sends: totals.sends + 3,
      cancels: 1, blocked: 0, mediaProcessed: totals.mediaProcessed, messagesRead: totals.messagesRead
    };
    var shares = [0.62, 0.31, 0.07];
    var seen = [NOW - 40 * 1000, NOW - 3 * HOUR, NOW - 2 * DAY];
    var byAgent = empty ? [] : AGENTS.map(function (agent, i) {
      var calls = Math.round(totals.calls * shares[i]);
      return {
        agent: agent, calls: calls, errors: Math.round(totals.errors * shares[i]),
        sends: Math.round(totals.sends * shares[i]), p50Ms: 60 + i * 40, p95Ms: 320 + i * 500,
        lastCallAt: windowMs < 2 * DAY && i === 2 ? null : seen[i]
      };
    }).filter(function (a) { return a.calls > 0; });
    var byTool = empty ? [] : TOOLS.map(function (t, i) {
      var calls = Math.round(totals.calls * t[1]);
      return { tool: t[0], calls: calls, errors: i === 3 ? Math.round(totals.errors * 0.6) : (i === 5 ? Math.round(totals.errors * 0.4) : 0), p95Ms: t[2] };
    });
    return {
      windowMs: windowMs, generatedAt: NOW, totals: totals, previousTotals: previousTotals,
      byAgent: byAgent, byTool: byTool, timeline: timeline, session: sessions.open
    };
  }

  var calls = [];
  (function () {
    seed = 3;
    var errors = [
      ['error', 'MEDIA_EXPIRED: mídia antiga demais, o WhatsApp já descartou o arquivo', 'wa_media'],
      ['denied', 'rascunho exige acknowledge NEVER_CONTACTED', 'wa_send_text'],
      ['error', 'AMBIGUOUS_CONTACT: "ana" casou com 2 contatos', 'wa_send_text']
    ];
    for (var i = 0; i < 100; i++) {
      var tool = pick(TOOLS);
      var e = i % 9 === 2 ? errors[(i / 9 | 0) % errors.length] : null;
      calls.push({
        ts: NOW - i * 97 * 1000,
        traceId: 'c' + (100000 + i * 7919).toString(16) + '-' + (i * 2654435761 >>> 0).toString(16) + '-4e0e',
        agent: i % 5 === 0 ? 'codex' : 'claude-code',
        tool: e ? e[2] : tool[0],
        durationMs: Math.round(tool[2] * (0.4 + rnd())),
        status: e ? e[0] : 'ok',
        error: e ? e[1] : null
      });
    }
  })();

  var audit = [];
  (function () {
    var defs = [
      ['send.completed', 'ok', CHATS[0].jid, {}],
      ['draft.created', 'ok', CHATS[3].jid, {}],
      ['media.materialized', 'ok', CHATS[1].jid, {}],
      ['send.blocked', 'denied', 'status@broadcast', { reason: 'status@broadcast está na blocklist padrão' }],
      ['send.cancelled', 'ok', CHATS[3].jid, { stage: 'typing' }],
      ['send.cancelled', 'ok', CHATS[0].jid, { stage: 'draft' }],
      ['alias.set', 'ok', CHATS[5].jid, { alias: 'mãe' }],
      ['send.failed', 'error', CHATS[2].jid, { reason: 'timeout aguardando ack do WhatsApp' }],
      ['session.paired', 'ok', null, {}]
    ];
    for (var i = 0; i < 50; i++) {
      var d = defs[i % defs.length];
      audit.push({ ts: NOW - i * 23 * MIN, traceId: 't' + i, agent: i % 4 === 0 ? 'codex' : 'claude-code', action: d[0], chatJid: d[2], outcome: d[1], detail: d[3] });
    }
  })();

  var sessions = {
    open: { state: 'open', me: ME, qrDataUrl: null, since: NOW - (3 * HOUR + 12 * MIN), lastError: null },
    pairing: { state: 'pairing', me: null, qrDataUrl: fakeQrDataUrl(0), since: NOW - 30000, lastError: null },
    connecting: { state: 'connecting', me: null, qrDataUrl: null, since: NOW - 5000, lastError: null },
    close: { state: 'close', me: null, qrDataUrl: null, since: NOW - 20 * MIN, lastError: 'sessão deslogada: é preciso parear de novo' }
  };

  // ------------------------------------------------------------------ gate

  var drafts = [
    {
      id: '7a1c2e9b0d4f3a21', chatJid: CHATS[0].jid, name: 'Ana', maskedNumber: '+55 51 ****-7777',
      bubbles: ['Vou chegar tarde hoje, por volta das 21h.', 'Guarda janta?'], mediaPath: null, warnings: [], mentions: 0,
      agent: 'claude-code', createdAt: NOW - 78000, expiresAt: NOW + 222000
    },
    {
      id: '3f9e8d7c6b5a4021', chatJid: CHATS[3].jid, name: 'Grupo da corrida', maskedNumber: 'group',
      bubbles: ['@5551977776666 o percurso de sábado já está no grupo, confere?'], mediaPath: null,
      warnings: ['GROUP_CHAT'], mentions: 1, agent: 'codex', createdAt: NOW - 259000, expiresAt: NOW + 41000
    }
  ];
  var sends = [
    { sendId: 'snd_mock_1', chatJid: CHATS[3].jid, name: 'Grupo da corrida', stage: 'typing', bubblesTotal: 3, bubblesSent: 1, agent: 'claude-code', startedAt: NOW - 8000 }
  ];

  function gate(empty) {
    var elapsed = Date.now() - NOW;
    var live = sends.map(function (s) {
      var sent = Math.min(s.bubblesTotal - 1, s.bubblesSent + Math.floor(elapsed / 9000));
      return Object.assign({}, s, { bubblesSent: sent });
    });
    return {
      sendsLastHour: empty ? 0 : 3, sendsPerHour: 10, quietHours: { active: false, window: '23:00-07:00' },
      draftTtlMs: 300000,
      drafts: empty ? [] : drafts.filter(function (d) { return d.expiresAt > Date.now(); }).map(function (d) {
        var view = Object.assign({}, d);
        delete view.token;
        return view;
      }),
      sends: empty ? [] : live
    };
  }

  // ---------------------------------------------------------------- status

  function status(empty) {
    return {
      version: '0.1.0', pid: 48861, go: 'go1.26.0', startedAt: NOW - 3 * HOUR, service: 'launchd (local.whats-bridge)',
      schemaVersion: 2, dbBytes: empty ? 98304 : 3456789,
      media: { bytes: empty ? 0 : 134217728, files: empty ? 0 : 412, measuredAt: NOW },
      retention: { messagesDays: 365, mediaDays: 30, metricsDays: 30, last: { at: NOW - 2 * HOUR, result: { messages: 0, mediaFiles: 12, calls: 380, drafts: 4 } } },
      historyDays: 7, mediaQueue: { running: 0, queued: 0, max: 10 }, eventStreams: 1,
      whisperModel: { name: 'ggml-large-v3-turbo.bin', present: true }, stateDirMode: '700'
    };
  }

  // ----------------------------------------------------------------- busca

  var corpus = [
    { chat: CHATS[3], sender: 'Bruno', when: NOW - 40 * MIN, source: 'text', text: 'Fechou, sábado às 7h no parque então, quem leva água?' },
    { chat: CHATS[1], sender: null, when: NOW - DAY, source: 'transcript', text: 'o pix da inscrição da corrida cai direto na minha chave, depois te mando o print' },
    { chat: CHATS[4], sender: 'Carla', when: NOW - 3 * DAY, source: 'text', text: 'Alguém consegue trazer o livro do mês para a próxima reunião?' },
    { chat: CHATS[0], sender: null, when: NOW - 4 * HOUR, source: 'text', text: 'Não esquece de pagar o pix do condomínio hoje' },
    { chat: CHATS[2], sender: null, when: NOW - 2 * DAY, source: 'transcript', text: 'toda vez que eu fecho o app ele desloga, aí tenho que pedir o código de novo' },
    { chat: CHATS[5], sender: null, when: NOW - 5 * HOUR, source: 'text', text: 'Domingo vai ter churrasco aqui, avisa a Ana' }
  ];

  function normalize(s) { return s.normalize('NFD').replace(/[̀-ͯ]/g, '').toLowerCase(); }

  function searchHits(q) {
    var terms = normalize(q).split(/\s+/).map(function (t) { return t.replace(/\*$/, ''); }).filter(Boolean);
    return corpus.filter(function (m) {
      var n = normalize(m.text);
      return terms.every(function (t) { return n.indexOf(t) !== -1; });
    }).map(function (m) {
      var n = normalize(m.text);
      var snippet = '';
      var pos = 0;
      terms.map(function (t) { return [n.indexOf(t), t.length]; }).sort(function (a, b) { return a[0] - b[0]; }).forEach(function (hit) {
        if (hit[0] < pos) return;
        snippet += m.text.slice(pos, hit[0]) + '«' + m.text.slice(hit[0], hit[0] + hit[1]) + '»';
        pos = hit[0] + hit[1];
      });
      snippet += m.text.slice(pos);
      return {
        message: { id: 'm' + m.when, chatJid: m.chat.jid, senderName: m.sender, fromMe: false, ts: m.when, type: m.source === 'transcript' ? 'audio' : 'text', text: m.text },
        chatName: m.chat.name, source: m.source, snippet: snippet
      };
    });
  }

  // ------------------------------------------------------------ instâncias

  /**
   * Seletor de conta: três contas, uma fora do ar. A atual é a da `port` da query (ou a
   * primeira) e, como no /health do mock, o rótulo e a cor dela vêm de `label` e `color`
   * da query. `?mock=empty` tem uma conta só, e o seletor não aparece.
   */
  function instances(empty, selfState) {
    var list = [
      { port: 7790, publicPort: 8443, label: 'Pessoal', color: '#2563eb', state: 'open' },
      { port: 7791, publicPort: 8444, label: 'Business', color: '#16a34a', state: 'pairing' },
      { port: 7790, publicPort: null, label: null, color: null, state: 'offline' }
    ];
    if (empty) list = list.slice(0, 1);
    var current = Number(qs.get('port'));
    var selfIndex = Math.max(0, list.map(function (i) { return i.port; }).indexOf(current));
    return list.map(function (inst, i) {
      var self = i === selfIndex;
      return { port: inst.port, publicPort: inst.publicPort,
        label: self ? qs.get('label') || null : inst.label,
        color: self ? qs.get('color') || null : inst.color,
        state: self ? selfState : inst.state, self: self };
    });
  }

  // ------------------------------------------------------- modo automático

  /*
   * O modo autoreply no mock: ?mock=1 já mostra a seção. &auto=off começa com o modo
   * desligado e &auto=disabled simula um daemon sem WA_AUTOREPLY_ENABLED (a seção some).
   */
  var AUTO_PAUSE_MS = 12 * HOUR;
  var autoMode = { paused: qs.get('auto') === 'off', changedAt: NOW - 3 * HOUR - 41 * MIN };
  function autoChat(jid, phoneJid, name, state, lastAgo, msgs, extra) {
    var c = { chatJid: jid, phoneJid: phoneJid, name: name, state: state, pausedUntil: null, consult: null, messages: [] };
    var n = msgs.length;
    msgs.forEach(function (m, i) {
      c.messages.push({ id: jid + i, ts: NOW - lastAgo - (n - 1 - i) * MIN, from: m[0], type: m[2] || 'text', text: m[1], deleted: false });
    });
    c.last = { from: msgs[n - 1][0], ts: NOW - lastAgo };
    return Object.assign(c, extra || {});
  }
  var autoChats = [
    autoChat('5548900004471@s.whatsapp.net', null, 'Marina', 'on', 2 * MIN,
      [['person', 'tem como os alunos reservarem sozinhos?'], ['bot', 'Tem sim! Cada aluno reserva pelo app, dentro das vagas da turma'], ['bot', 'Quer testar 15 dias? Te mando o link']]),
    autoChat('200000000001932@lid', '5547900001932@s.whatsapp.net', 'Diego', 'on', 9 * MIN,
      [['bot', 'Hoje você controla as mensalidades como?'], ['person', 'planilha e muito print de pix kkk']]),
    autoChat('5551900000918@s.whatsapp.net', null, 'Ana Paula', 'waiting', 14 * MIN,
      [['person', 'consegue estornar a mensalidade de dezembro?'], ['bot', 'Deixa eu ver isso aqui e já te falo']],
      { consult: { askedAt: NOW - 13 * MIN } }),
    autoChat('5511900000385@s.whatsapp.net', null, 'Henrique', 'takeover', 2 * HOUR + 20 * MIN,
      [['person', 'fechado, posso pagar o anual com o cupom?'], ['you', 'Pode sim, te mando o passo a passo']],
      { pausedUntil: NOW - 2 * HOUR - 20 * MIN + AUTO_PAUSE_MS }),
    autoChat('5548900005108@s.whatsapp.net', null, 'Luciana', 'paused', 3 * HOUR,
      [['person', 'somos uma arena com 6 professores'], ['bot', 'Que legal! Me passa o melhor horário pra gente conversar com calma']]),
    autoChat('5547900006610@s.whatsapp.net', null, 'Rafael', 'on', 31 * MIN,
      [['person', 'como libero uma vaga avulsa na quinta?'], ['bot', 'Na Agenda, toca na aula de quinta e depois em Aula avulsa']]),
    autoChat('5541900002287@s.whatsapp.net', null, 'Beatriz', 'takeover', 6 * HOUR + 8 * MIN,
      [['bot', 'Seu pacote renova dia 2'], ['you', 'Bia, já ajustei aqui pra você']],
      { pausedUntil: NOW - 6 * HOUR - 8 * MIN + AUTO_PAUSE_MS }),
    autoChat('5547900002210@s.whatsapp.net', null, null, 'on', 1 * MIN,
      [['person', 'oi, vi o anúncio do app']])
  ];
  autoChats.sort(function (a, b) { return b.last.ts - a.last.ts; });

  function autoStatus() {
    return {
      enabled: qs.get('auto') !== 'disabled', paused: autoMode.paused, pausedReason: autoMode.paused ? 'manual' : null,
      changedAt: autoMode.changedAt, active: qs.get('auto') !== 'disabled' && !autoMode.paused,
      limits: { perHour: 60, perDay: 300, chatMinIntervalMs: 20000, inboundWindowMs: 600000, maxChars: 1500, takeoverPauseMs: AUTO_PAUSE_MS, ownerPerHour: 20, approvalWindowMs: 1800000, approvalConversationMs: 86400000 },
      counters: { sentLastHour: 4, sentLastDay: 31, refusedLastHour: 0, attemptsInWindow: 2, failedInWindow: 0, ownerSentLastHour: 1, approvalsUsedLastHour: 0 },
      pausedChats: [], owner: '+55 51 ****-0000', followUp: { enabled: false, active: false, perDay: 20, chatIntervalMs: 259200000, inboundWindowMs: 2592000000, maxUnanswered: 2, sentLastHour: 0, sentLastDay: 0, refusedLastHour: 0 },
      chat: null
    };
  }

  function autoList() {
    var counts = { all: autoChats.length, on: 0, waiting: 0, takeover: 0, paused: 0 };
    autoChats.forEach(function (c) { counts[c.state]++; });
    return {
      windowMs: 86400000, conversationsLastDay: 14, consults: { lastDay: 2, open: counts.waiting },
      counts: counts, truncated: false, chats: autoChats
    };
  }

  function autoChatSwitch(jid, pause) {
    var c = autoChats.filter(function (x) { return x.chatJid === jid; })[0];
    if (c) {
      if (pause) { c.state = 'paused'; c.pausedUntil = null; }
      else { c.state = c.consult ? 'waiting' : 'on'; c.pausedUntil = null; }
    }
    return { chat: { chatJid: jid, paused: pause, reason: pause ? 'manual' : null, pausedUntil: null } };
  }

  // ------------------------------------------------------------- roteador

  function fetchMock(path, method, body, variant, state) {
    return new Promise(function (resolve, reject) {
      setTimeout(function () {
        if (variant === 'error' && path.indexOf('/health') !== 0) {
          reject(new TypeError('daemon indisponível (mock)'));
          return;
        }
        var empty = variant === 'empty';
        var sessionVariant = (variant === 'pairing' || variant === 'close' || variant === 'connecting') ? variant : 'open';
        if (path.indexOf('/health') === 0) {
          resolve({ ok: true, version: '0.1.0', session: { state: sessions[sessionVariant].state, since: NOW }, account: { label: qs.get('label'), description: null, color: qs.get('color'), tokenPath: '~/.whats-bridge/token' } });
        } else if (path.indexOf('/metrics/summary') === 0) {
          resolve(summaryFor(state.windowMs, empty));
        } else if (path.indexOf('/metrics/calls') === 0) {
          var cq = new URLSearchParams(path.split('?')[1] || '');
          var list = calls;
          if (cq.get('errors') === 'true') {
            var since = Date.now() - Number(cq.get('window'));
            list = calls.filter(function (c) { return c.status === 'error' && c.ts >= since; });
          }
          resolve({ calls: empty ? [] : list.slice(0, state.callsLimit) });
        } else if (path.indexOf('/metrics/audit') === 0) {
          resolve({ events: empty ? [] : audit.slice(0, state.auditLimit) });
        } else if (path.indexOf('/session/pair') === 0) {
          resolve({ started: true });
        } else if (path.indexOf('/session') === 0) {
          var s = sessions[sessionVariant];
          if (sessionVariant === 'pairing') s.qrDataUrl = fakeQrDataUrl(Math.floor(Date.now() / 20000));
          resolve(s);
        } else if (path.indexOf('/gate/drafts/') === 0 && method === 'POST') {
          var id = decodeURIComponent(path.split('/')[3]);
          var target = drafts.filter(function (d) { return d.id === id; })[0];
          var approving = path.split('/')[4] === 'confirm';
          var refusal = approving && target ? confirmRefusal(target, body) : null;
          if (refusal) { reject(refusal); return; }
          drafts = drafts.filter(function (d) { return d.id !== id; });
          if (!approving) resolve({ discarded: !!target });
          else if (!target) reject(mockError('DRAFT_NOT_FOUND', 'draft not found or already expired'));
          else resolve(startSend(target));
        } else if (path.indexOf('/chats/') === 0 && method === 'POST') {
          var readJid = decodeURIComponent(path.split('/')[2]);
          unread.forEach(function (c) { if (c.jid === readJid) c.unreadCount = 0; });
          resolve({ ok: true });
        } else if (path.indexOf('/chats') === 0) {
          resolve({ chats: empty ? [] : unread.filter(function (c) { return c.unreadCount > 0; }) });
        } else if (path.indexOf('/messages') === 0) {
          var mq = new URLSearchParams(path.split('?')[1] || '');
          resolve({ messages: (threads[mq.get('chat')] || []).slice(0, Number(mq.get('limit')) || 50) });
        } else if (path.indexOf('/media/') === 0) {
          resolve({ messageId: decodeURIComponent(path.split('/')[2]), kind: 'audio', transcript: 'chego em dez minutos, pode ir pedindo', error: null });
        } else if (path.indexOf('/send/draft') === 0) {
          draftReply(body, resolve, reject);
        } else if (path.indexOf('/send/confirm') === 0) {
          var mine = drafts.filter(function (d) { return d.token === (body && body.confirmToken); })[0];
          if (!mine) reject(mockError('DRAFT_NOT_FOUND', 'confirmation token not found'));
          else { drafts = drafts.filter(function (d) { return d !== mine; }); resolve(startSend(mine)); }
        } else if (path.indexOf('/send/discard') === 0) {
          var kept = drafts.length;
          drafts = drafts.filter(function (d) { return d.token !== (body && body.confirmToken); });
          resolve({ discarded: drafts.length < kept });
        } else if (path.indexOf('/gate') === 0) {
          resolve(gate(empty));
        } else if (path.indexOf('/send/cancel') === 0) {
          sends = sends.filter(function (x) { return x.sendId !== (body && body.sendId); });
          resolve({ cancelled: true, stage: 'typing' });
        } else if (path.indexOf('/auto/chats/') === 0 && method === 'POST') {
          resolve(autoChatSwitch(decodeURIComponent(path.split('/')[3]), path.split('/')[4] === 'pause'));
        } else if (path.indexOf('/auto/chats') === 0) {
          if (qs.get('auto') === 'disabled') { reject(mockError('AUTOREPLY_DISABLED', 'the autoreply mode is not available on this daemon')); return; }
          resolve(autoList());
        } else if (path.indexOf('/auto/pause') === 0 || path.indexOf('/auto/resume') === 0) {
          autoMode.paused = path.indexOf('/auto/pause') === 0;
          autoMode.changedAt = Date.now();
          resolve(autoStatus());
        } else if (path.indexOf('/auto') === 0) {
          resolve(autoStatus());
        } else if (path.indexOf('/status') === 0) {
          resolve(status(empty));
        } else if (path.indexOf('/instances') === 0) {
          resolve({ instances: instances(empty, sessions[sessionVariant].state) });
        } else if (path.indexOf('/search') === 0) {
          var q = new URLSearchParams(path.split('?')[1] || '').get('q') || '';
          resolve({ hits: empty ? [] : searchHits(q) });
        } else {
          reject(new Error('rota mock desconhecida: ' + path));
        }
      }, 120);
    });
  }

  // ------------------------------------------------------------------ unread

  var unread = [
    { jid: CHATS[0].jid, name: 'Ana', isGroup: false, lastMessageAt: NOW - 3 * MIN, unreadCount: 2 },
    { jid: CHATS[3].jid, name: 'Grupo da corrida', isGroup: true, lastMessageAt: NOW - 9 * MIN, unreadCount: 14 },
    { jid: CHATS[2].jid, name: null, isGroup: false, lastMessageAt: NOW - 50 * MIN, unreadCount: 1 }
  ];

  function msg(id, chat, minutesAgo, fields) {
    return Object.assign({
      id: id, chatJid: chat.jid, senderJid: chat.jid, senderName: null, fromMe: false, ts: NOW - minutesAgo * MIN,
      type: 'text', text: null, caption: null, viewOnce: false, quotedText: null, hasMedia: false, mediaState: 'none',
      editedAt: null, deletedAt: null
    }, fields);
  }

  // Newest first, like GET /messages.
  var threads = {};
  threads[CHATS[0].jid] = [
    msg('a4', CHATS[0], 3, { type: 'audio', text: '[Áudio]', hasMedia: true, mediaState: 'pending' }),
    msg('a3', CHATS[0], 4, { text: 'Você passa no mercado antes de vir?', quotedText: 'Chego umas 19h' }),
    msg('a2', CHATS[0], 55, { fromMe: true, text: 'Chego umas 19h', editedAt: NOW - 54 * MIN }),
    msg('a1', CHATS[0], 60, { text: 'Que horas você chega hoje?' })
  ];
  threads[CHATS[3].jid] = [
    msg('g3', CHATS[3], 9, { senderName: 'Diego', text: 'Alguém tem garrafa de água sobrando?' }),
    msg('g2', CHATS[3], 12, { senderName: 'Bruno', type: 'image', text: '[Imagem] percurso de sábado', caption: 'percurso de sábado', hasMedia: true, mediaState: 'ready' }),
    msg('g1', CHATS[3], 20, { senderName: 'Carla', deletedAt: NOW - 19 * MIN })
  ];
  threads[CHATS[2].jid] = [
    msg('p1', CHATS[2], 50, { text: 'Saiu do app de novo, mesma coisa de ontem' })
  ];

  function mockError(code, message, detail) {
    var e = new Error(message);
    e.code = code;
    e.detail = detail || null;
    e.http = true;
    return e;
  }

  /**
   * The mock POST /send/draft. To see each gate error on the dashboard, start the reply with
   * "!" and the code: !RATE_LIMITED, !BLOCKED, !SHUTTING_DOWN. "!QUIET" and "!NEW" produce the
   * warnings that ask for an extra confirmation.
   */
  function draftReply(body, resolve, reject) {
    var text = String((body && body.text) || '');
    var forced = /^!([A-Z_]+)/.exec(text);
    var warnings = [];
    if (forced && forced[1] === 'QUIET') warnings.push('QUIET_HOURS');
    else if (forced && forced[1] === 'NEW') warnings.push('NEVER_CONTACTED');
    else if (forced && forced[1] === 'RATE_LIMITED') { reject(mockError('RATE_LIMITED', 'chat interval', { scope: 'chat', retryAfterMs: 42000 })); return; }
    else if (forced) { reject(mockError(forced[1], 'mock ' + forced[1])); return; }
    if (drafts.some(function (d) { return d.chatJid === body.to && d.expiresAt > Date.now(); })) {
      reject(mockError('DRAFT_ALREADY_PENDING', 'there is already a pending draft for this chat'));
      return;
    }
    var chat = CHATS.filter(function (c) { return c.jid === body.to; })[0] || { jid: body.to, name: null };
    var group = /@g\.us$/.test(chat.jid);
    if (group) warnings.push('GROUP_CHAT');
    var bubbles = text.split(/\n{2,}/).filter(Boolean);
    var token = 'mock-token-' + Date.now();
    var draft = {
      id: 'mock' + Date.now().toString(16), token: token, chatJid: chat.jid, name: chat.name,
      maskedNumber: group ? 'group' : '+55 51 ****-' + chat.jid.slice(9, 13), bubbles: bubbles, mediaPath: null,
      warnings: warnings, mentions: 0, agent: 'dashboard', createdAt: Date.now(), expiresAt: Date.now() + 300000
    };
    drafts.push(draft);
    resolve({
      confirmToken: token, action: 'send', targetPreview: null, chatJid: chat.jid, resolvedName: chat.name,
      maskedNumber: draft.maskedNumber, lastContactAt: NOW - HOUR, neverContacted: false, bubbles: bubbles, mediaPath: null,
      quotedPreview: null, mentionsPreview: [], estimatedDelayMs: 4000 + bubbles.length * 3500, warnings: warnings,
      expiresAt: draft.expiresAt
    });
  }

  /** What the gate would refuse when approving by id: another action, or a missing confirmation. */
  function confirmRefusal(draft, body) {
    if (draft.action && draft.action !== 'send') {
      return mockError('WRONG_DRAFT_ACTION', 'this draft is another action', { action: draft.action });
    }
    var missing = [];
    var warnings = draft.warnings || [];
    var acknowledged = (body && body.acknowledge) || [];
    if (warnings.indexOf('NEVER_CONTACTED') !== -1 && acknowledged.indexOf('NEVER_CONTACTED') === -1) missing.push('acknowledge:NEVER_CONTACTED');
    if (warnings.indexOf('QUIET_HOURS') !== -1 && !(body && body.urgent)) missing.push('urgent');
    return missing.length ? mockError('CONFIRMATION_REQUIRED', 'additional confirmation required', { missing: missing }) : null;
  }

  /** Confirms a draft: it becomes a send that lasts a few seconds and joins the conversation. */
  function startSend(draft) {
    var send = {
      sendId: 'snd_mock_' + Date.now(), chatJid: draft.chatJid, name: draft.name, stage: 'typing',
      bubblesTotal: draft.bubbles.length, bubblesSent: 0, agent: 'dashboard', startedAt: Date.now(), until: Date.now() + 12000
    };
    sends.push(send);
    setTimeout(function () {
      if (sends.indexOf(send) === -1) return;
      sends = sends.filter(function (x) { return x !== send; });
      var chat = { jid: draft.chatJid };
      threads[draft.chatJid] = draft.bubbles.map(function (b, i) {
        return msg('sent' + Date.now() + i, chat, 0, { fromMe: true, text: b, ts: Date.now() + i });
      }).reverse().concat(threads[draft.chatJid] || []);
    }, 12000);
    return { sendId: send.sendId, etaMs: 12000 };
  }

  // ------------------------------------------------------------ feed fake

  var incoming = [
    { chat: CHATS[2], sender: null, type: 'text', text: 'Saiu do app de novo, mesma coisa de ontem' },
    { chat: CHATS[3], sender: 'Diego', type: 'text', text: 'Alguém tem garrafa de água sobrando?' },
    { chat: CHATS[1], sender: null, type: 'image', text: '[Imagem] foto da largada', caption: 'foto da largada' },
    { chat: CHATS[0], sender: null, type: 'audio', text: '[Áudio enviado]' },
    { chat: CHATS[4], sender: 'Carla', type: 'text', text: 'Amanhã não vai ter reunião, choveu demais' }
  ];
  var nextIncoming = 0;

  function toEvent(m, ts) {
    return {
      chatName: m.chat.name,
      message: { id: 'live' + ts, chatJid: m.chat.jid, senderName: m.sender, fromMe: false, ts: ts, type: m.type, text: m.text, caption: m.caption || null, hasMedia: m.type !== 'text' }
    };
  }

  /** Simula o stream /events: 3 mensagens recentes na hora e uma nova a cada 7s. */
  function startFeed(cb) {
    [3, 2, 1].forEach(function (i) { cb(toEvent(incoming[i], Date.now() - i * 4 * MIN)); });
    return setInterval(function () {
      cb(toEvent(incoming[nextIncoming++ % incoming.length], Date.now()));
    }, 7000);
  }

  window.WA_MOCK = { fetch: fetchMock, startFeed: startFeed };
})();

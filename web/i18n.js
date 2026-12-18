/**
 * whats-bridge · dashboard strings. Plain JS, no build step and no CDN.
 *
 * The language comes from the browser (navigator.languages): the first one with a
 * dictionary here wins, English is the fallback. ?lang=pt or ?lang=en forces one.
 *
 * In index.html, data-i18n="key" fills the text of an element and
 * data-i18n-attr="attr:key,attr:key" fills attributes. A string may carry <b>, <code> and
 * <m> (monospace) spans and {slot} placeholders, which are replaced by the child element
 * with the same data-slot. Everything is built with DOM nodes, never innerHTML.
 *
 * To add a language, add a dictionary with the same keys and its default locale.
 */
(function () {
  'use strict';

  var DEFAULT_LOCALE = { pt: 'pt-BR', en: 'en-US' };

  var DICT = {
    pt: {
      'title': 'whats-bridge · painel',
      'title.account': '{label} · whats-bridge',

      'auth.sub': 'Painel local, protegido pelo token desta instância.',
      'auth.placeholder': 'cole o token aqui',
      'auth.submit': 'Entrar',
      'auth.hintPath': 'O token fica em {path}, gerado no primeiro boot.',
      'auth.hintOpen': 'O jeito mais fácil: <code>whats-bridge open</code> abre o painel já autenticado.',
      'auth.hintStore': 'Fica salvo só neste navegador. Cada número tem o próprio daemon e o próprio token.',
      'auth.invalid': 'Token inválido ou expirado. Cole o token atual.',
      'auth.missing': 'Cole o token antes de continuar.',

      'account.labelTitle': 'Rótulo desta instância (account.json)',
      'account.switch': 'Trocar de conta',
      'account.menu': 'Contas desta máquina',
      'account.port': 'porta {port}',
      'account.noAddress': '{state} · sem endereço para esta origem',

      'top.searchAria': 'Buscar mensagens (atalho ⌘K)',
      'top.search': 'Buscar mensagens e áudios',
      'top.window': 'Janela de tempo',
      'top.pause': 'Pausar atualização',
      'top.resume': 'Retomar atualização',
      'top.changeToken': 'Trocar token de acesso',

      'live.connecting': 'conectando',
      'live.paused': 'pausado',
      'live.offline': 'sem conexão',
      'live.now': 'ao vivo · agora',
      'live.ago': 'ao vivo · há {n}s',

      'banner.title': 'Daemon fora do ar.',
      'banner.retry': '{text} Nova tentativa em {retry}.',
      'banner.retryNow': 'Tentar agora',
      'banner.noAnswer': 'Sem resposta em {host}.',
      'banner.stale': 'Sem resposta em {host}. Mostrando os dados de {time}.',
      'daemon.down': 'Daemon fora do ar',
      'daemon.downDot': 'Daemon fora do ar.',
      'daemon.error': 'O daemon respondeu com erro: {msg}',

      'window.3600000.range': 'última hora',
      'window.3600000.bucket': 'a cada 5 min',
      'window.3600000.vs': 'vs hora anterior',
      'window.86400000.range': 'últimas 24h',
      'window.86400000.bucket': 'por hora',
      'window.86400000.vs': 'vs 24h anteriores',
      'window.604800000.range': 'últimos 7 dias',
      'window.604800000.bucket': 'por dia',
      'window.604800000.vs': 'vs semana anterior',
      'window.2592000000.range': 'últimos 30 dias',
      'window.2592000000.bucket': 'por dia',
      'window.2592000000.vs': 'vs 30 dias anteriores',

      'time.now': 'agora',
      'time.seconds': 'há {n}s',
      'time.minutes': 'há {n} min',
      'time.hours': 'há {n}h',
      'time.days.one': 'há {n} dia',
      'time.days.other': 'há {n} dias',
      'days.one': '{n} dia',
      'days.other': '{n} dias',

      'copy.manual': 'Copie à mão: {text}',

      'session.aria': 'Sessão do WhatsApp',
      'session.label': 'Sessão',
      'session.loading': 'Carregando',
      'session.none': 'Sem dados',
      'session.open': 'Conectado',
      'session.pairing': 'Aguardando pareamento',
      'session.connecting': 'Conectando',
      'session.close': 'Desconectado',
      'session.offline': 'Fora do ar',
      'session.unknown': 'Desconhecido',
      'session.since': 'desde {when}',
      'session.sinceUp': 'desde {when} · {uptime} no ar',

      'gauge.sent': 'Envios na última hora',
      'gauge.sentFull': 'limite atingido: novos envios esperam a janela andar',
      'gauge.sentFree': '{n} livres · janela móvel de 1h',
      'gauge.quiet': 'Horário de silêncio',
      'gauge.quietOn': 'ativo',
      'gauge.quietOff': 'inativo',
      'gauge.quietHint': 'nessa janela o envio exige urgent',
      'gauge.quietWindow': '{from} às {to} · nessa janela o envio exige urgent',
      'gauge.gate': 'Gate de envio',
      'gauge.pending': ' aguardando aprovação',
      'gauge.gateHint': '{sends} · {blocked}',
      'gauge.sends.one': '{n} envio em andamento',
      'gauge.sends.other': '{n} envios em andamento',
      'gauge.blocked.one': '{n} bloqueio na janela',
      'gauge.blocked.other': '{n} bloqueios na janela',

      'hero.repair': 'Parear de novo',
      'hero.logs': 'Ver logs',

      'pair.aria': 'Pareamento',
      'pair.qrAlt': 'QR de pareamento do WhatsApp',
      'pair.waiting': 'Aguardando pareamento',
      'pair.title': 'Conecte o seu WhatsApp',
      'pair.qrHint': 'O QR troca a cada ~20s; o próximo aparece aqui sozinho.',
      'pair.step1': 'No celular, abra o WhatsApp e vá em <b>Aparelhos conectados</b>.',
      'pair.step2': 'Toque em <b>Conectar um aparelho</b> e aponte para o QR.',
      'pair.step3': 'Espere a sincronização: os últimos {days} de conversa entram nos primeiros minutos.',
      'pair.noDays': 'nenhum dia (histórico desligado)',
      'pair.note': 'O whats-bridge usa uma biblioteca não oficial. Use no seu número, sem disparo em massa: a conta pode ser banida.',

      'drafts.title': 'Aguardando aprovação',
      'drafts.sub': 'rascunhos do gate',
      'drafts.empty': 'Nenhum rascunho esperando você.',
      'drafts.emptyNote': 'Quando um agente preparar um envio, ele aparece aqui até ser aprovado (aqui ou no agente) ou expirar.',
      'drafts.agent': 'agente',
      'drafts.edit': 'edita mensagem enviada',
      'drafts.delete': 'apaga para todos',
      'drafts.mentions.one': 'menciona {n} pessoa',
      'drafts.mentions.other': 'menciona {n} pessoas',
      'drafts.discard': 'Descartar',
      'drafts.discarded': 'Rascunho descartado. Se o agente tentar confirmar, recebe DRAFT_NOT_FOUND.',
      'drafts.gone': 'Esse rascunho já tinha expirado ou sido usado.',
      'drafts.discardFailed': 'Não deu para descartar: {msg}',
      'drafts.footnote': 'Aprovar aqui envia na hora, com as mesmas regras do gate. Edição e exclusão só são aprovadas no agente.',
      'drafts.approve': 'Aprovar e enviar',
      'drafts.approved': 'Envio aprovado pelo painel.',
      'drafts.expiresIn': 'expira em {time}',
      'drafts.expired': 'expirado',
      'warning.NEVER_CONTACTED': 'nunca contatado',
      'warning.QUIET_HOURS': 'horário de silêncio',
      'warning.GROUP_CHAT': 'grupo',
      'warning.LARGE_TEXT': 'texto longo',

      'sends.title': 'Enviando agora',
      'sends.sub': 'com digitação simulada',
      'sends.empty': 'Nada saindo agora.',
      'sends.emptyNote': 'Envio confirmado aparece aqui bolha a bolha, e dá para cancelar até a última sair.',
      'sends.progress.one': '{sent} de {n} bolha · {stage}',
      'sends.progress.other': '{sent} de {n} bolhas · {stage}',
      'sends.cancel': 'Cancelar',
      'sends.cancelled': 'Cancelado antes da próxima bolha.',
      'sends.finished': 'Esse envio já tinha terminado.',
      'sends.cancelFailed': 'Não deu para cancelar: {msg}',
      'stage.queued': 'na fila',
      'stage.reading': 'lendo a conversa',
      'stage.typing': 'digitando',
      'stage.sending': 'enviando',

      'feed.title': 'Ao vivo',
      'feed.sub': 'mensagens chegando',
      'feed.reconnecting': 'reconectando ao stream...',
      'feed.empty': 'Silêncio por aqui.',
      'feed.emptyNote': 'Mensagens novas aparecem assim que chegam, pelo stream <m>/events</m>.',
      'media.audio': 'áudio',
      'media.image': 'imagem',
      'media.video': 'vídeo',
      'media.document': 'documento',
      'media.sticker': 'figurinha',

      'kpi.aria': 'Indicadores da janela',
      'kpi.calls': 'Chamadas dos agentes',
      'kpi.errors': 'Erros',
      'kpi.errorsShare': '{pct} das chamadas',
      'kpi.errorsNone': 'nenhum erro',
      'kpi.errorsOpen': 'Ver as chamadas com erro',
      'kpi.sends': 'Envios',
      'kpi.blocked': 'Bloqueios',
      'kpi.blockedNote': 'o gate barrou envio para destino bloqueado',
      'kpi.blockedNone': 'nenhum',
      'kpi.media': 'Mídias processadas',
      'kpi.reads': '{n} leituras de conversa',

      'chart.title': 'Atividade',
      'chart.sub': '{range}, {bucket}',
      'chart.aria': 'Chamadas e envios {bucket} em {range}',
      'chart.calls': 'chamadas',
      'chart.errors': 'com erro',
      'chart.sends': 'envios',
      'chart.limit': 'limite por hora',
      'chart.sendsAxis': 'ENVIOS',
      'chart.sendsOf': '{n} de {limit}',
      'chart.empty': 'Nenhuma atividade nesta janela.',
      'chart.emptyNote': 'Plugue o MCP no seu agente: <m>whats-bridge setup</m>',

      'agents.title': 'Agentes',
      'agents.sub': 'o painel só entra quando envia',
      'agents.empty': 'Nenhum agente chamou o whats-bridge nesta janela.',
      'agents.seen': 'visto {when}',
      'agents.calls': 'calls',
      'agents.errors': 'erros',
      'agents.sends': 'envios',

      'tools.sub': 'chamadas, erros e p95',
      'tools.usage': 'uso',
      'tools.calls': 'calls',
      'tools.errors': 'erros',
      'tools.empty': 'Nenhuma tool chamada nesta janela.',

      'audit.title': 'Auditoria',
      'audit.sub': 'envios, bloqueios e sessão',
      'audit.more': 'ver mais',
      'audit.empty': 'Nenhum evento ainda.',
      'audit.emptyNote': 'Envios, bloqueios e pareamentos aparecem aqui conforme acontecem.',
      'audit.draft.created': 'rascunho criado',
      'audit.draft.expired': 'rascunho expirou',
      'audit.draft.discarded': 'rascunho descartado',
      'audit.send.confirmed': 'envio confirmado',
      'audit.send.completed': 'envio concluído',
      'audit.send.cancelled': 'envio cancelado',
      'audit.send.failed': 'envio falhou',
      'audit.send.blocked': 'envio bloqueado',
      'audit.message.edited': 'mensagem editada',
      'audit.message.deleted': 'mensagem apagada para todos',
      'audit.media.materialized': 'mídia processada',
      'audit.session.paired': 'sessão pareada',
      'audit.session.lost': 'sessão perdida',
      'audit.alias.set': 'apelido definido',
      'audit.profile.changed': 'perfil alterado',
      'audit.outcome': '{label} · {outcome}',

      'status.ok': 'ok',
      'status.error': 'erro',
      'status.denied': 'negado',

      'calls.title': 'Chamadas recentes',
      'calls.sub': 'clique num erro para ver o detalhe',
      'calls.subErrors': 'só as com erro, {range}. Clique numa para ver o detalhe',
      'calls.errorsOnly': 'só erros',
      'calls.more': 'ver as 100',
      'calls.time': 'hora',
      'calls.agent': 'agente',
      'calls.duration': 'duração',
      'calls.empty': 'Nenhuma chamada registrada.',
      'calls.emptyErrors': 'Nenhuma chamada com erro na janela ({range}).',
      'calls.error': 'erro',
      'calls.copySearch': 'copiar busca no log',
      'calls.copied': 'Comando copiado: cole no terminal.',

      'list.less': 'mostrar menos',

      'health.title': 'Saúde da instalação',
      'health.sub': 'o que antes só aparecia no terminal',
      'health.version': 'Versão',
      'health.versionValue': 'v{version} · desde {when}',
      'health.db': 'Banco',
      'health.media': 'Mídia em disco',
      'health.mediaValue': '{bytes} · {files} arquivos',
      'health.service': 'Serviço',
      'health.retention': 'Retenção',
      'health.retentionValue': 'mensagens {messages} · mídia {media} · métricas {metrics}',
      'health.never': 'nunca',
      'health.cleanup': 'Última limpeza',
      'health.cleanupValue': '{when} · {files} arquivos, {messages} mensagens',
      'health.cleanupNone': 'ainda não rodou',
      'health.history': 'Histórico',
      'health.historyValue': '{n} dias no pareamento',
      'health.historyOff': 'desligado',
      'health.queue': 'Fila de mídia',
      'health.queueValue': '{running} rodando · {queued} na fila (teto {max})',
      'health.streams.one': '{n} conectado',
      'health.streams.other': '{n} conectados',
      'health.transcription': 'Transcrição',
      'health.modelMissing': 'modelo ausente',
      'health.permissions': 'Permissões',
      'health.stateDir': 'pasta de estado {mode}',
      'health.stateDirBad': 'pasta de estado {mode} (esperado 700)',

      'inbox.title': 'Não lidas',
      'inbox.sub': 'leia e responda sem sair do painel',
      'inbox.listAria': 'Conversas com mensagens não lidas',
      'inbox.empty': 'Nenhuma conversa com mensagem não lida.',
      'inbox.emptyNote': 'Quando chegar mensagem nova, a conversa aparece aqui.',
      'inbox.pick': 'Escolha uma conversa para ler. Abrir não marca como lida.',
      'inbox.unread.one': '{n} não lida',
      'inbox.unread.other': '{n} não lidas',
      'inbox.markRead': 'Marcar como lida',
      'inbox.marked': 'Conversa marcada como lida.',
      'inbox.markFailed': 'Não deu para marcar como lida: {msg}',
      'inbox.close': 'Fechar conversa',
      'inbox.loading': 'Carregando mensagens...',
      'inbox.loadFailed': 'Não deu para carregar as mensagens: {msg}',
      'inbox.noMessages': 'Nenhuma mensagem guardada desta conversa.',
      'inbox.you': 'Você',
      'inbox.deleted': 'mensagem apagada',
      'inbox.edited': 'editada',
      'inbox.viewOnce': 'visualização única',
      'inbox.transcribe': 'Transcrever',
      'inbox.transcribing': 'Transcrevendo...',
      'inbox.transcriptEmpty': 'Sem fala reconhecida.',
      'inbox.mediaFailed': 'Não deu para processar a mídia: {msg}',
      'inbox.replyLabel': 'Resposta',
      'inbox.replyPlaceholder': 'Escreva a resposta. Nada é enviado antes de você conferir a prévia.',
      'inbox.preview': 'Ver prévia',
      'inbox.previewTitle': 'Prévia do envio',
      'inbox.previewTo': 'para {name}',
      'inbox.delay': 'sai em cerca de {time}, com digitação simulada',
      'inbox.confirm': 'Confirmar envio',
      'inbox.discarded': 'Rascunho descartado.',
      'inbox.sendFailed': 'O envio falhou e a mensagem pode não ter saído: {msg}',
      'phone.group': 'grupo',
      'phone.none': 'sem número',
      'inbox.queued': 'Envio confirmado. Acompanhe em "Enviando agora".',
      'inbox.sending': 'Enviando a sua resposta...',

      'gate.ackNever': 'Sei que é o primeiro contato com este número',
      'gate.ackQuiet': 'Enviar mesmo no horário de silêncio',
      'gateerr.RATE_LIMITED.hour': 'Limite de envios por hora atingido. Espere a janela de 1h andar antes de tentar de novo.',
      'gateerr.RATE_LIMITED.day': 'Limite de envios por dia atingido. Tente de novo quando a janela de 24h andar.',
      'gateerr.RATE_LIMITED.chat': 'Esta conversa recebeu um envio há pouco. Tente de novo em {time}.',
      'gateerr.RATE_LIMITED.new_contacts': 'Limite de primeiros contatos atingido. Por enquanto, escreva só para quem já conversou com você.',
      'gateerr.RATE_LIMITED.whatsapp_quota': 'O WhatsApp está limitando novas conversas nesta conta. Espere antes de iniciar outra.',
      'gateerr.RATE_LIMITED.other': 'Limite de envios atingido: {msg}',
      'gateerr.CONFIRMATION_REQUIRED': 'Marque as confirmações do rascunho para liberar o envio.',
      'gateerr.DRAFT_ALREADY_PENDING': 'Esta conversa já tem um rascunho esperando. Aprove ou descarte em "Aguardando aprovação" e tente de novo.',
      'gateerr.DRAFT_NOT_FOUND': 'Este rascunho expirou ou já foi usado. Gere a prévia de novo.',
      'gateerr.BLOCKED': 'Esta conversa está na blocklist: o gate não envia para ela.',
      'gateerr.SHUTTING_DOWN': 'O daemon está reiniciando. Tente de novo em instantes; o rascunho continua válido até expirar.',
      'gateerr.WRONG_DRAFT_ACTION': 'Este rascunho é uma edição ou exclusão: aprove no agente.',
      'gateerr.VALIDATION': 'O gate recusou a mensagem: {msg}',
      'gateerr.INTERNAL': 'O daemon falhou ao processar (o WhatsApp pode estar desconectado). Confira a sessão no topo e tente de novo.',
      'gateerr.GROUP_NOT_SYNCED': 'A lista de participantes deste grupo ainda não chegou. Tente de novo em instantes.',
      'gateerr.MEDIA_NOT_FOUND': 'O arquivo deste rascunho não existe mais. Descarte e peça ao agente para gerar de novo.',
      'gateerr.MEDIA_PATH_FORBIDDEN': 'O arquivo deste rascunho fica em uma pasta protegida. Descarte e peça ao agente para usar outro.',
      'gateerr.offline': 'Daemon fora do ar. Nada foi enviado.',
      'gateerr.other': '{code}: {msg}',

      'footer.note': 'whats-bridge · dados locais, sem telemetria',
      'footer.mock': 'modo mock',

      'search.aria': 'Buscar mensagens',
      'search.label': 'Buscar',
      'search.placeholder': 'Buscar em todas as conversas e transcrições',
      'search.results': 'Resultados',
      'search.navigate': '↑↓ navegar',
      'search.close': 'esc fecha',
      'search.tips': 'ignora acentos · <m>termo*</m> busca prefixo · áudio só depois de transcrito',
      'search.hint': 'Digite pelo menos 2 letras. Ex.: pix, reuniao, deslog*',
      'search.failed': 'A busca falhou: {msg}',
      'search.none': 'Nada encontrado. A busca só enxerga áudio que já foi transcrito.',
      'search.you': 'você',
      'search.transcript': 'transcrição',
      'search.text': 'texto',

      'repair.title': 'Parear de novo?',
      'repair.p1': 'Este aparelho sai de <b>Aparelhos conectados</b> no celular, a sessão é descartada e um QR novo aparece aqui.',
      'repair.p2': 'Vale a pena para importar o histórico recente. Enquanto você não escanear, nenhum agente lê ou envia.',
      'repair.cancel': 'Cancelar',
      'repair.ok': 'Descartar sessão e gerar QR',
      'repair.done': 'Aparelho desvinculado. O QR aparece aqui em instantes.',
      'repair.failed': 'Não deu para parear de novo: {msg}',

      'logs.title': 'Logs do daemon',
      'logs.p1': 'O painel não lê arquivos do disco. No terminal, na pasta do whats-bridge:',
      'logs.note': 'Para seguir uma chamada específica, use o traceId do detalhe em "Chamadas recentes".',
      'logs.copy': 'Copiar comando',
      'logs.copied': 'Comando copiado.',
      'logs.close': 'Fechar'
    },

    en: {
      'title': 'whats-bridge · dashboard',
      'title.account': '{label} · whats-bridge',

      'auth.sub': "Local dashboard, protected by this instance's token.",
      'auth.placeholder': 'paste the token here',
      'auth.submit': 'Sign in',
      'auth.hintPath': 'The token lives in {path}, created on the first boot.',
      'auth.hintOpen': 'The easiest way: <code>whats-bridge open</code> opens the dashboard already signed in.',
      'auth.hintStore': 'It is stored in this browser only. Each number has its own daemon and its own token.',
      'auth.invalid': 'Invalid or expired token. Paste the current one.',
      'auth.missing': 'Paste the token before continuing.',

      'account.labelTitle': 'Label of this instance (account.json)',
      'account.switch': 'Switch account',
      'account.menu': 'Accounts on this machine',
      'account.port': 'port {port}',
      'account.noAddress': '{state} · no address for this origin',

      'top.searchAria': 'Search messages (shortcut ⌘K)',
      'top.search': 'Search messages and audio',
      'top.window': 'Time window',
      'top.pause': 'Pause updates',
      'top.resume': 'Resume updates',
      'top.changeToken': 'Change access token',

      'live.connecting': 'connecting',
      'live.paused': 'paused',
      'live.offline': 'no connection',
      'live.now': 'live · now',
      'live.ago': 'live · {n}s ago',

      'banner.title': 'Daemon is down.',
      'banner.retry': '{text} Retrying in {retry}.',
      'banner.retryNow': 'Retry now',
      'banner.noAnswer': 'No answer from {host}.',
      'banner.stale': 'No answer from {host}. Showing the data from {time}.',
      'daemon.down': 'Daemon is down',
      'daemon.downDot': 'Daemon is down.',
      'daemon.error': 'The daemon answered with an error: {msg}',

      'window.3600000.range': 'last hour',
      'window.3600000.bucket': 'every 5 min',
      'window.3600000.vs': 'vs previous hour',
      'window.86400000.range': 'last 24h',
      'window.86400000.bucket': 'per hour',
      'window.86400000.vs': 'vs previous 24h',
      'window.604800000.range': 'last 7 days',
      'window.604800000.bucket': 'per day',
      'window.604800000.vs': 'vs previous week',
      'window.2592000000.range': 'last 30 days',
      'window.2592000000.bucket': 'per day',
      'window.2592000000.vs': 'vs previous 30 days',

      'time.now': 'now',
      'time.seconds': '{n}s ago',
      'time.minutes': '{n} min ago',
      'time.hours': '{n}h ago',
      'time.days.one': '{n} day ago',
      'time.days.other': '{n} days ago',
      'days.one': '{n} day',
      'days.other': '{n} days',

      'copy.manual': 'Copy it by hand: {text}',

      'session.aria': 'WhatsApp session',
      'session.label': 'Session',
      'session.loading': 'Loading',
      'session.none': 'No data',
      'session.open': 'Connected',
      'session.pairing': 'Waiting for pairing',
      'session.connecting': 'Connecting',
      'session.close': 'Disconnected',
      'session.offline': 'Offline',
      'session.unknown': 'Unknown',
      'session.since': 'since {when}',
      'session.sinceUp': 'since {when} · up for {uptime}',

      'gauge.sent': 'Sends in the last hour',
      'gauge.sentFull': 'limit reached: new sends wait for the window to move',
      'gauge.sentFree': '{n} left · rolling 1h window',
      'gauge.quiet': 'Quiet hours',
      'gauge.quietOn': 'active',
      'gauge.quietOff': 'inactive',
      'gauge.quietHint': 'in this window a send needs urgent',
      'gauge.quietWindow': '{from} to {to} · in this window a send needs urgent',
      'gauge.gate': 'Send gate',
      'gauge.pending': ' awaiting approval',
      'gauge.gateHint': '{sends} · {blocked}',
      'gauge.sends.one': '{n} send in progress',
      'gauge.sends.other': '{n} sends in progress',
      'gauge.blocked.one': '{n} block in the window',
      'gauge.blocked.other': '{n} blocks in the window',

      'hero.repair': 'Pair again',
      'hero.logs': 'View logs',

      'pair.aria': 'Pairing',
      'pair.qrAlt': 'WhatsApp pairing QR code',
      'pair.waiting': 'Waiting for pairing',
      'pair.title': 'Connect your WhatsApp',
      'pair.qrHint': 'The QR changes every ~20s; the next one shows up here on its own.',
      'pair.step1': 'On your phone, open WhatsApp and go to <b>Linked devices</b>.',
      'pair.step2': 'Tap <b>Link a device</b> and point it at the QR.',
      'pair.step3': 'Wait for the sync: the last {days} of conversation come in during the first minutes.',
      'pair.noDays': 'no days (history is off)',
      'pair.note': 'whats-bridge uses an unofficial library. Use it on your own number, with no bulk messaging: the account can be banned.',

      'drafts.title': 'Awaiting approval',
      'drafts.sub': 'gate drafts',
      'drafts.empty': 'No drafts waiting for you.',
      'drafts.emptyNote': 'When an agent prepares a send, it shows up here until it is approved (here or in the agent) or expires.',
      'drafts.agent': 'agent',
      'drafts.edit': 'edits a sent message',
      'drafts.delete': 'deletes for everyone',
      'drafts.mentions.one': 'mentions {n} person',
      'drafts.mentions.other': 'mentions {n} people',
      'drafts.discard': 'Discard',
      'drafts.discarded': 'Draft discarded. If the agent tries to confirm it, it gets DRAFT_NOT_FOUND.',
      'drafts.gone': 'That draft had already expired or been used.',
      'drafts.discardFailed': 'Could not discard: {msg}',
      'drafts.footnote': 'Approving here sends right away, under the same gate rules. Edits and deletes are approved only in the agent.',
      'drafts.approve': 'Approve and send',
      'drafts.approved': 'Send approved from the dashboard.',
      'drafts.expiresIn': 'expires in {time}',
      'drafts.expired': 'expired',
      'warning.NEVER_CONTACTED': 'never contacted',
      'warning.QUIET_HOURS': 'quiet hours',
      'warning.GROUP_CHAT': 'group',
      'warning.LARGE_TEXT': 'long text',

      'sends.title': 'Sending now',
      'sends.sub': 'with simulated typing',
      'sends.empty': 'Nothing going out right now.',
      'sends.emptyNote': 'A confirmed send shows up here bubble by bubble, and you can cancel it until the last one goes out.',
      'sends.progress.one': '{sent} of {n} bubble · {stage}',
      'sends.progress.other': '{sent} of {n} bubbles · {stage}',
      'sends.cancel': 'Cancel',
      'sends.cancelled': 'Cancelled before the next bubble.',
      'sends.finished': 'That send had already finished.',
      'sends.cancelFailed': 'Could not cancel: {msg}',
      'stage.queued': 'queued',
      'stage.reading': 'reading the chat',
      'stage.typing': 'typing',
      'stage.sending': 'sending',

      'feed.title': 'Live',
      'feed.sub': 'incoming messages',
      'feed.reconnecting': 'reconnecting to the stream...',
      'feed.empty': 'All quiet here.',
      'feed.emptyNote': 'New messages show up as soon as they arrive, through the <m>/events</m> stream.',
      'media.audio': 'audio',
      'media.image': 'image',
      'media.video': 'video',
      'media.document': 'document',
      'media.sticker': 'sticker',

      'kpi.aria': 'Window indicators',
      'kpi.calls': 'Agent calls',
      'kpi.errors': 'Errors',
      'kpi.errorsShare': '{pct} of calls',
      'kpi.errorsNone': 'no errors',
      'kpi.errorsOpen': 'Show the failed calls',
      'kpi.sends': 'Sends',
      'kpi.blocked': 'Blocks',
      'kpi.blockedNote': 'the gate stopped a send to a blocked destination',
      'kpi.blockedNone': 'none',
      'kpi.media': 'Media processed',
      'kpi.reads': '{n} chat reads',

      'chart.title': 'Activity',
      'chart.sub': '{range}, {bucket}',
      'chart.aria': 'Calls and sends {bucket}, {range}',
      'chart.calls': 'calls',
      'chart.errors': 'failed',
      'chart.sends': 'sends',
      'chart.limit': 'hourly limit',
      'chart.sendsAxis': 'SENDS',
      'chart.sendsOf': '{n} of {limit}',
      'chart.empty': 'No activity in this window.',
      'chart.emptyNote': 'Plug the MCP server into your agent: <m>whats-bridge setup</m>',

      'agents.title': 'Agents',
      'agents.sub': 'the dashboard only counts when it sends',
      'agents.empty': 'No agent called whats-bridge in this window.',
      'agents.seen': 'seen {when}',
      'agents.calls': 'calls',
      'agents.errors': 'errors',
      'agents.sends': 'sends',

      'tools.sub': 'calls, errors and p95',
      'tools.usage': 'usage',
      'tools.calls': 'calls',
      'tools.errors': 'errors',
      'tools.empty': 'No tool called in this window.',

      'audit.title': 'Audit',
      'audit.sub': 'sends, blocks and session',
      'audit.more': 'show more',
      'audit.empty': 'No events yet.',
      'audit.emptyNote': 'Sends, blocks and pairings show up here as they happen.',
      'audit.draft.created': 'draft created',
      'audit.draft.expired': 'draft expired',
      'audit.draft.discarded': 'draft discarded',
      'audit.send.confirmed': 'send confirmed',
      'audit.send.completed': 'send completed',
      'audit.send.cancelled': 'send cancelled',
      'audit.send.failed': 'send failed',
      'audit.send.blocked': 'send blocked',
      'audit.message.edited': 'message edited',
      'audit.message.deleted': 'message deleted for everyone',
      'audit.media.materialized': 'media processed',
      'audit.session.paired': 'session paired',
      'audit.session.lost': 'session lost',
      'audit.alias.set': 'alias set',
      'audit.profile.changed': 'profile changed',
      'audit.outcome': '{label} · {outcome}',

      'status.ok': 'ok',
      'status.error': 'error',
      'status.denied': 'denied',

      'calls.title': 'Recent calls',
      'calls.sub': 'click an error to see the detail',
      'calls.subErrors': 'failed only, {range}. Click one to see the detail',
      'calls.errorsOnly': 'errors only',
      'calls.more': 'show all 100',
      'calls.time': 'time',
      'calls.agent': 'agent',
      'calls.duration': 'duration',
      'calls.empty': 'No calls recorded.',
      'calls.emptyErrors': 'No failed calls in the window ({range}).',
      'calls.error': 'error',
      'calls.copySearch': 'copy log search',
      'calls.copied': 'Command copied: paste it in a terminal.',

      'list.less': 'show less',

      'health.title': 'Installation health',
      'health.sub': 'what used to show up only in the terminal',
      'health.version': 'Version',
      'health.versionValue': 'v{version} · since {when}',
      'health.db': 'Database',
      'health.media': 'Media on disk',
      'health.mediaValue': '{bytes} · {files} files',
      'health.service': 'Service',
      'health.retention': 'Retention',
      'health.retentionValue': 'messages {messages} · media {media} · metrics {metrics}',
      'health.never': 'never',
      'health.cleanup': 'Last cleanup',
      'health.cleanupValue': '{when} · {files} files, {messages} messages',
      'health.cleanupNone': 'has not run yet',
      'health.history': 'History',
      'health.historyValue': '{n} days at pairing',
      'health.historyOff': 'off',
      'health.queue': 'Media queue',
      'health.queueValue': '{running} running · {queued} queued (cap {max})',
      'health.streams.one': '{n} connected',
      'health.streams.other': '{n} connected',
      'health.transcription': 'Transcription',
      'health.modelMissing': 'model missing',
      'health.permissions': 'Permissions',
      'health.stateDir': 'state folder {mode}',
      'health.stateDirBad': 'state folder {mode} (expected 700)',

      'inbox.title': 'Unread',
      'inbox.sub': 'read and reply without leaving the dashboard',
      'inbox.listAria': 'Chats with unread messages',
      'inbox.empty': 'No chats with unread messages.',
      'inbox.emptyNote': 'When a new message arrives, the chat shows up here.',
      'inbox.pick': 'Pick a chat to read. Opening it does not mark it as read.',
      'inbox.unread.one': '{n} unread',
      'inbox.unread.other': '{n} unread',
      'inbox.markRead': 'Mark as read',
      'inbox.marked': 'Chat marked as read.',
      'inbox.markFailed': 'Could not mark as read: {msg}',
      'inbox.close': 'Close chat',
      'inbox.loading': 'Loading messages...',
      'inbox.loadFailed': 'Could not load the messages: {msg}',
      'inbox.noMessages': 'No stored messages for this chat.',
      'inbox.you': 'You',
      'inbox.deleted': 'message deleted',
      'inbox.edited': 'edited',
      'inbox.viewOnce': 'view once',
      'inbox.transcribe': 'Transcribe',
      'inbox.transcribing': 'Transcribing...',
      'inbox.transcriptEmpty': 'No speech recognized.',
      'inbox.mediaFailed': 'Could not process the media: {msg}',
      'inbox.replyLabel': 'Reply',
      'inbox.replyPlaceholder': 'Write the reply. Nothing is sent before you check the preview.',
      'inbox.preview': 'Preview',
      'inbox.previewTitle': 'Send preview',
      'inbox.previewTo': 'to {name}',
      'inbox.delay': 'goes out in about {time}, with simulated typing',
      'inbox.confirm': 'Confirm send',
      'inbox.discarded': 'Draft discarded.',
      'inbox.sendFailed': 'The send failed and the message may not have gone out: {msg}',
      'phone.group': 'group',
      'phone.none': 'no number',
      'inbox.queued': 'Send confirmed. Follow it under "Sending now".',
      'inbox.sending': 'Sending your reply...',

      'gate.ackNever': 'I know this is the first contact with this number',
      'gate.ackQuiet': 'Send even during quiet hours',
      'gateerr.RATE_LIMITED.hour': 'Hourly send limit reached. Wait for the 1h window to move before trying again.',
      'gateerr.RATE_LIMITED.day': 'Daily send limit reached. Try again once the 24h window moves.',
      'gateerr.RATE_LIMITED.chat': 'This chat just got a send. Try again in {time}.',
      'gateerr.RATE_LIMITED.new_contacts': 'First contact limit reached. For now, write only to people you have talked to before.',
      'gateerr.RATE_LIMITED.whatsapp_quota': 'WhatsApp is limiting new conversations on this account. Wait before starting another one.',
      'gateerr.RATE_LIMITED.other': 'Send limit reached: {msg}',
      'gateerr.CONFIRMATION_REQUIRED': 'Tick the confirmations on the draft to release the send.',
      'gateerr.DRAFT_ALREADY_PENDING': 'This chat already has a draft waiting. Approve or discard it under "Awaiting approval" and try again.',
      'gateerr.DRAFT_NOT_FOUND': 'This draft expired or was already used. Create the preview again.',
      'gateerr.BLOCKED': 'This chat is on the blocklist: the gate does not send to it.',
      'gateerr.SHUTTING_DOWN': 'The daemon is restarting. Try again in a moment; the draft stays valid until it expires.',
      'gateerr.WRONG_DRAFT_ACTION': 'This draft is an edit or a delete: approve it in the agent.',
      'gateerr.VALIDATION': 'The gate refused the message: {msg}',
      'gateerr.INTERNAL': 'The daemon failed to process this (WhatsApp may be disconnected). Check the session at the top and try again.',
      'gateerr.GROUP_NOT_SYNCED': 'The member list of this group has not arrived yet. Try again in a moment.',
      'gateerr.MEDIA_NOT_FOUND': 'The file of this draft no longer exists. Discard it and ask the agent to create it again.',
      'gateerr.MEDIA_PATH_FORBIDDEN': 'The file of this draft is in a protected folder. Discard it and ask the agent to use another one.',
      'gateerr.offline': 'Daemon is down. Nothing was sent.',
      'gateerr.other': '{code}: {msg}',

      'footer.note': 'whats-bridge · local data, no telemetry',
      'footer.mock': 'mock mode',

      'search.aria': 'Search messages',
      'search.label': 'Search',
      'search.placeholder': 'Search all chats and transcripts',
      'search.results': 'Results',
      'search.navigate': '↑↓ navigate',
      'search.close': 'esc closes',
      'search.tips': 'ignores accents · <m>term*</m> matches a prefix · audio only once transcribed',
      'search.hint': 'Type at least 2 letters. E.g.: invoice, meeting, logo*',
      'search.failed': 'Search failed: {msg}',
      'search.none': 'Nothing found. Search only sees audio that has already been transcribed.',
      'search.you': 'you',
      'search.transcript': 'transcript',
      'search.text': 'text',

      'repair.title': 'Pair again?',
      'repair.p1': 'This device is removed from <b>Linked devices</b> on your phone, the session is discarded and a new QR shows up here.',
      'repair.p2': 'Worth it to import the recent history. Until you scan it, no agent can read or send.',
      'repair.cancel': 'Cancel',
      'repair.ok': 'Discard session and show QR',
      'repair.done': 'Device unlinked. The QR shows up here in a moment.',
      'repair.failed': 'Could not pair again: {msg}',

      'logs.title': 'Daemon logs',
      'logs.p1': 'The dashboard does not read files from disk. In a terminal, in the whats-bridge folder:',
      'logs.note': 'To follow a specific call, use the traceId from the detail in "Recent calls".',
      'logs.copy': 'Copy command',
      'logs.copied': 'Command copied.',
      'logs.close': 'Close'
    }
  };

  /** Picks the language and the locale used to format dates and numbers. */
  function detect() {
    var forced = new URLSearchParams(location.search).get('lang');
    var wanted = forced ? [forced] : (navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language || '']);
    for (var i = 0; i < wanted.length; i++) {
      var tag = String(wanted[i] || '');
      var base = tag.toLowerCase().split('-')[0];
      if (Object.prototype.hasOwnProperty.call(DICT, base)) {
        return { lang: base, locale: tag.indexOf('-') > 0 ? tag : DEFAULT_LOCALE[base] };
      }
    }
    return { lang: 'en', locale: DEFAULT_LOCALE.en };
  }

  var picked = detect();
  // A tag the browser does not know how to format with falls back to the default locale.
  try { new Intl.NumberFormat(picked.locale); } catch (e) { picked.locale = DEFAULT_LOCALE[picked.lang]; }

  function raw(key) {
    var s = DICT[picked.lang][key];
    if (s == null) s = DICT.en[key];
    return s == null ? key : s;
  }

  /** The string of key, with each {name} replaced by vars.name. */
  function t(key, vars) {
    var s = raw(key);
    if (!vars) return s;
    return s.replace(/\{(\w+)\}/g, function (m, name) {
      return vars[name] == null ? m : String(vars[name]);
    });
  }

  /** Plural form: key.one when n is 1, key.other otherwise; {n} is filled with n. */
  function tn(key, n, vars) {
    var all = { n: n };
    for (var k in vars || {}) all[k] = vars[k];
    return t(key + (n === 1 ? '.one' : '.other'), all);
  }

  var RICH = /<(b|code|m)>([^<]*)<\/\1>|\{(\w+)\}/g;

  function setText(node, str) {
    var slots = {};
    var hasOther = false;
    Array.prototype.forEach.call(node.children, function (child) {
      var name = child.getAttribute('data-slot');
      if (name) slots[name] = child; else hasOther = true;
    });
    RICH.lastIndex = 0;
    if (!RICH.test(str)) {
      if (!hasOther) { node.textContent = str; return; }
      // An icon plus a label: keep the elements, replace only the text.
      Array.prototype.slice.call(node.childNodes).forEach(function (child) {
        if (child.nodeType === 3) node.removeChild(child);
      });
      node.appendChild(document.createTextNode(str));
      return;
    }
    while (node.firstChild) node.removeChild(node.firstChild);
    var last = 0;
    var m;
    RICH.lastIndex = 0;
    while ((m = RICH.exec(str))) {
      if (m.index > last) node.appendChild(document.createTextNode(str.slice(last, m.index)));
      if (m[3]) {
        if (slots[m[3]]) node.appendChild(slots[m[3]]);
      } else {
        var child = document.createElement(m[1] === 'm' ? 'span' : m[1]);
        if (m[1] === 'm') child.className = 'mono';
        child.textContent = m[2];
        node.appendChild(child);
      }
      last = RICH.lastIndex;
    }
    if (last < str.length) node.appendChild(document.createTextNode(str.slice(last)));
  }

  /** Fills every data-i18n and data-i18n-attr under root. */
  function apply(root) {
    Array.prototype.forEach.call(root.querySelectorAll('[data-i18n]'), function (node) {
      setText(node, raw(node.getAttribute('data-i18n')));
    });
    Array.prototype.forEach.call(root.querySelectorAll('[data-i18n-attr]'), function (node) {
      node.getAttribute('data-i18n-attr').split(',').forEach(function (pair) {
        var parts = pair.split(':');
        node.setAttribute(parts[0].trim(), raw(parts[1].trim()));
      });
    });
  }

  document.documentElement.lang = picked.lang === 'pt' ? 'pt-BR' : picked.lang;
  apply(document);

  window.WA_I18N = { lang: picked.lang, locale: picked.locale, t: t, tn: tn, apply: apply };
})();

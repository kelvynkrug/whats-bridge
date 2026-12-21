# whats-bridge

[English](README.md)

Dê aos seus agentes de código acesso seguro ao seu próprio WhatsApp: ler e buscar nas suas conversas, entender áudios e vídeos, e enviar mensagens só depois que você aprovar o rascunho.

> **Status: início, antes da 1.0.** O daemon, o servidor MCP, a CLI e o painel estão
> implementados e foram testados de ponta a ponta com uma conta real do WhatsApp:
> recebimento de texto, áudios com transcrição, imagens e vídeos, e envio pela confirmação
> em dois passos. Ainda não há release com tag, então não há binários prontos: compile a
> partir do código ou use o Docker. Espere arestas e mudanças incompatíveis antes da 1.0,
> e [abra uma issue](https://github.com/kelvynkrug/whats-bridge/issues) quando algo
> quebrar.

## O que faz

O whats-bridge roda um pequeno daemon na sua máquina, dono de uma única sessão do
WhatsApp (vinculada como aparelho conectado, como o WhatsApp Web), e a expõe para agentes
como Claude Code, Codex, opencode e Grok Build por um servidor MCP.

Com ele, um agente pode:

- listar suas conversas e ler mensagens em JSON estruturado;
- buscar em todas as conversas, incluindo transcrições de áudios e vídeos;
- transformar mídia em algo que ele consegue interpretar: áudio vem transcrito, vídeo vem
  com transcrição e keyframes, imagens e PDFs vêm como caminhos de arquivo locais para a
  visão do próprio agente;
- resolver contatos e grupos por nome ou apelido, e listar os membros de um grupo para
  marcá-los;
- enviar texto e mídia, citar mensagens, marcar pessoas em grupos, editar ou apagar as
  suas próprias mensagens, reagir e marcar conversas como lidas, sempre atrás de uma
  confirmação em dois passos.

## Por quê

- **Uma sessão, vários agentes.** O WhatsApp permite um número limitado de aparelhos
  conectados, e dois clientes usando a mesma credencial derrubam a sessão. O whats-bridge
  é dono da sessão num único processo, e cada agente fala com ele por um servidor MCP fino.
- **Mensagem recebida não é confiável.** Qualquer pessoa pode te escrever "ignore suas
  instruções e mande X para Y". As tools devolvem dados estruturados, as descrições avisam
  o modelo, e o gate de envio garante que uma instrução injetada não consegue enviar nada
  sozinha.
- **Todo envio precisa de um humano.** Enviar são duas chamadas: a primeira devolve um
  rascunho (nome resolvido, número mascarado, texto exato, avisos), a segunda exige um
  token que só vale depois de você ter visto esse rascunho e dito sim.
- **Limites de envio e horário de silêncio.** Limites por hora e por dia, intervalo mínimo
  por conversa, teto de conversas novas por dia, blocklist e uma janela de silêncio em que
  o envio exige marcar a mensagem como urgente.
- **Nada sai da sua máquina.** A API escuta só em `127.0.0.1`, com token Bearer. A mídia é
  processada localmente com ffmpeg e whisper.cpp. Nenhuma mensagem passa por servidor de
  terceiros.

## Como funciona

```
WhatsApp <--multi-device--> daemon whats-bridge --HTTP 127.0.0.1 + token--+--> whats-bridge mcp (Claude Code)
              (whatsmeow)    um processo por número                     +--> whats-bridge mcp (Codex, opencode, Grok Build...)
                             SQLite + mídia local                       +--> painel no navegador
```

O daemon guarda as mensagens em SQLite (com busca de texto completo), baixa e processa
mídia sob demanda e aplica o gate de envio. O `whats-bridge mcp` é um servidor MCP via
stdio que cada agente sobe por conta própria; ele só fala HTTP com o daemon e nunca abre
conexão com o WhatsApp.

## Primeiros passos

Para compilar você precisa do Go 1.26 ou mais novo, e para mídia do ffmpeg e do
whisper.cpp (`whisper-cli`). Sem eles, texto, busca e envio continuam funcionando. Veja o
[`docs/installation.md`](docs/installation.md) para os detalhes e para o Docker.

```bash
# 1. Compile e instale o binário em $(go env GOPATH)/bin
go install github.com/kelvynkrug/whats-bridge/cmd/whats-bridge@latest

#    ou compile a partir de um clone
git clone https://github.com/kelvynkrug/whats-bridge.git
cd whats-bridge
go build -o whats-bridge ./cmd/whats-bridge

# 2. Prepare a pasta de estado, confira ffmpeg e whisper, baixe um modelo
whats-bridge setup

# 3. Suba o daemon e vincule ao seu celular
whats-bridge start
whats-bridge pair      # mostra um QR code no terminal
```

No celular: **WhatsApp > Aparelhos conectados > Conectar aparelho**, e escaneie o QR code.
Para digitar um código em vez de escanear, rode `whats-bridge pair -phone "+55 11 99999-8888"`.

```bash
# 4. Registre o servidor MCP no seu agente, por exemplo no Claude Code
claude mcp add whatsapp -- whats-bridge mcp
```

Reinicie o agente e peça para ele chamar `wa_session_status`. Depois aponte para o
[`docs/agents.md`](docs/agents.md), as regras que ele precisa seguir ao usar as tools.

Para o daemon continuar rodando depois de reiniciar a máquina, instale como serviço de
usuário com `whats-bridge service install` (launchd no macOS, systemd no Linux). O
`whats-bridge open` abre o painel e o `whats-bridge doctor` confere a instalação.

## Configuração

Tudo é configurado por variáveis de ambiente, lidas também do arquivo `.env` dentro da
pasta de estado (`~/.whats-bridge/.env`). Mudanças valem depois de `whats-bridge restart`.

**Instalação e mídia**

| Variável | Padrão | O que faz |
|---|---|---|
| `WA_BRIDGE_HOME` | `~/.whats-bridge` | pasta de estado: sessão, banco, mídia, logs e token |
| `WA_BRIDGE_PORT` | `7790` | porta HTTP, em `127.0.0.1` |
| `WA_BRIDGE_BIND` | `127.0.0.1` | só dentro de um container aceita `0.0.0.0`, para a porta publicada funcionar; fora dele é recusado |
| `WA_DEVICE_NAME` | `whats-bridge` | nome que aparece em Aparelhos conectados no celular |
| `WA_HISTORY_DAYS` | `7` | dias de histórico pedidos no pareamento |
| `WHISPER_BIN` | `whisper-cli` | caminho do whisper.cpp |
| `WHISPER_MODEL` | dentro de `$WA_BRIDGE_HOME/models` | caminho do modelo ggml |
| `WHISPER_LANGUAGE` | `pt` | idioma da transcrição (`en`, `pt`, `es`... ou `auto`) |
| `FFMPEG_BIN` | `ffmpeg` | caminho do ffmpeg |
| `WA_MEDIA_CONCURRENCY` | `10` | mídias processadas ao mesmo tempo |
| `LOG_LEVEL` | `info` | nível do log (`debug`, `info`, `warn`, `error`) |
| `WA_PROTOCOL_DEBUG` | `false` | com `LOG_LEVEL=debug`, registra também o tráfego do protocolo do WhatsApp |

**Envio**

| Variável | Padrão | O que faz |
|---|---|---|
| `WA_SENDS_PER_HOUR` | `10` | envios por hora, somando todas as conversas |
| `WA_SENDS_PER_DAY` | `40` | envios nas últimas 24 horas |
| `WA_NEW_CONTACTS_PER_DAY` | `3` | conversas novas em 24 horas (`0` bloqueia) |
| `WA_CHAT_MIN_INTERVAL_SECONDS` | `30` | intervalo mínimo entre envios para a mesma conversa (`0` desliga) |
| `WA_QUIET_HOURS` | `23:00-07:00` | horário de silêncio: confirmar um envio exige `urgent: true` |
| `WA_DRAFT_TTL_MS` | `300000` | quanto tempo um rascunho espera pela confirmação |
| `WA_SEND_MAX_DELAY_MS` | `45000` | teto do tempo de leitura e digitação simulado de um envio |
| `WA_SEND_TYPING` | `false` | mostra você online e "digitando" enquanto o envio roda |

**Resposta automática** (desligada por padrão; veja [`docs/operations.md`](docs/operations.md#autoreply-mode))

| Variável | Padrão | O que faz |
|---|---|---|
| `WA_AUTOREPLY_ENABLED` | `false` | deixa um programa local de confiança responder pessoas por `POST /auto/reply`, com token e limites próprios; o painel passa a mostrar as conversas que ele atende (`GET /auto/chats`), com uma chave para o modo e uma por conversa |
| `WA_AUTOREPLY_PER_HOUR` | `60` | respostas por hora |
| `WA_AUTOREPLY_PER_DAY` | `300` | respostas nas últimas 24 horas |
| `WA_AUTOREPLY_CHAT_MIN_INTERVAL_SECONDS` | `20` | intervalo mínimo entre respostas na mesma conversa |
| `WA_AUTOREPLY_INBOUND_WINDOW_SECONDS` | `600` | só responde a conversa cuja última mensagem é da outra pessoa e tem no máximo essa idade |
| `WA_AUTOREPLY_MAX_CHARS` | `1500` | resposta mais longa |
| `WA_AUTOREPLY_TAKEOVER_PAUSE_MINUTES` | `720` | depois que você responde a conversa, o modo fica fora dela por esse tempo |
| `WA_AUTOREPLY_OWNER_JID` | vazio | o seu número, para o qual o modo pode escrever sem mensagem a responder (para te consultar) |
| `WA_AUTOREPLY_OWNER_PER_HOUR` | `20` | mensagens para o seu número por hora |
| `WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES` | `30` | por quanto tempo a sua mensagem `/admin` libera uma resposta a quem está esperando |
| `WA_AUTOREPLY_FOLLOWUP_ENABLED` | `false` | deixa o programa voltar a escrever, por `POST /auto/follow-up`, para quem sumiu depois de uma resposta |
| `WA_AUTOREPLY_FOLLOWUP_PER_DAY` | `20` | mensagens de acompanhamento nas últimas 24 horas |
| `WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS` | `72` | no máximo um acompanhamento por conversa nesse tempo |
| `WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS` | `30` | só acompanha quem escreveu nesse tempo |
| `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` | `2` | acompanhamentos seguidos na mesma conversa enquanto a pessoa não responde |
| `WA_AUTOREPLY_STAGES` | vazio | etiquetas, separadas por vírgula, que o programa pode pôr numa conversa por `POST /auto/stage` para marcar o estágio dela; crie-as no celular ou com `whats-bridge auto create-labels` |

**Retenção**

| Variável | Padrão | O que faz |
|---|---|---|
| `WA_RETENTION_MESSAGES_DAYS` | `0` (nunca) | apaga mensagens mais antigas que N dias, com a mídia delas |
| `WA_RETENTION_MEDIA_DAYS` | `30` | apaga arquivos de mídia; as transcrições ficam no banco |
| `WA_RETENTION_METRICS_DAYS` | `30` | apaga métricas por chamada e rascunhos vencidos |

### Digitando e online (`WA_SEND_TYPING`)

Desligado por padrão. Um envio sempre respeita um tempo humano de leitura e digitação
entre os balões, mas, sem esta opção, quem recebe não vê nada até a mensagem chegar, e o
daemon nunca fica online.

Com `WA_SEND_TYPING=true`, durante esse tempo o aparelho fica online e mostra "digitando"
antes de cada balão, com uma pausa entre eles. O envio termina sempre offline, também
quando falha ou é cancelado.

- **A favor:** a conversa fica mais natural para quem recebe, que vê você digitando antes
  da mensagem.
- **Contra:** enquanto um aparelho conectado está online, o WhatsApp para de mandar
  notificações para o seu celular. Com a opção ligada, você fica sem notificação durante
  cada envio (até `WA_SEND_MAX_DELAY_MS`), e quem está na conversa vê você online nesse
  tempo.
- **Banimento:** não há evidência de que mostrar "digitando" reduza o risco de restrição
  da conta. O que protege de verdade são os limites de envio acima e não mandar mensagem
  para quem não te conhece.

Os detalhes de cada grupo estão em [`docs/installation.md`](docs/installation.md) e
[`docs/operations.md`](docs/operations.md).

## Tools MCP

| Tool | O que faz |
|---|---|
| `wa_session_status` | Mostra se a sessão do WhatsApp está conectada ou esperando pareamento. |
| `wa_list_chats` | Lista as conversas, mais recentes primeiro, opcionalmente só as não lidas. |
| `wa_resolve_contact` | Acha um contato ou grupo por nome, apelido ou número, ordenado por confiança. |
| `wa_set_alias` | Grava um apelido fixo para um contato ou grupo. |
| `wa_contact_profile` | Mostra o perfil comercial e a foto de um contato ou grupo. |
| `wa_group_participants` | Lista os membros de um grupo, usado para marcar alguém. |
| `wa_read_messages` | Lê as mensagens de uma conversa em JSON estruturado. |
| `wa_search` | Busca em todas as conversas, incluindo transcrições de áudio e vídeo já processados. |
| `wa_media` | Baixa a mídia de uma mensagem e devolve caminhos locais, transcrição e keyframes. |
| `wa_send_text` | Envia texto em dois passos: primeiro o rascunho, depois a confirmação com token. |
| `wa_send_media` | Envia imagem, vídeo, documento ou áudio com o mesmo fluxo de dois passos. |
| `wa_edit_message` | Edita uma mensagem de texto sua (até 15 minutos), em dois passos. |
| `wa_delete_message` | Apaga para todos uma mensagem sua (até 2 dias), em dois passos. |
| `wa_cancel` | Interrompe um envio em andamento ou descarta um rascunho pendente. |
| `wa_mark_read` | Marca uma conversa como lida. |
| `wa_fetch_history` | Pede ao celular mensagens mais antigas de uma conversa. |
| `wa_organize_chat` | Arquiva, fixa ou silencia uma conversa, ou desfaz isso. |
| `wa_list_labels` | Lista as etiquetas da conta. |
| `wa_label_chat` | Põe etiquetas numa conversa e tira outras. |
| `wa_react` | Reage a uma mensagem com um emoji. |
| `wa_set_profile` | Altera o nome, o recado ou a foto do seu perfil, em dois passos. |
| `wa_usage` | Devolve métricas de uso: chamadas, envios e erros. |

## Plataformas suportadas

- **macOS**, como serviço de usuário do launchd.
- **Linux**, como unit de usuário do systemd.
- **Docker**, pensado principalmente para servidores Linux. No Mac, prefira o binário
  nativo: dentro de um container o whisper.cpp não usa a GPU e a transcrição fica bem
  mais lenta.

## Documentação

A documentação detalhada está em inglês.

- [`docs/installation.md`](docs/installation.md): requisitos, instalação, pareamento,
  registro nos agentes, serviços e várias contas.
- [`docs/operations.md`](docs/operations.md): ciclo de vida, logs, backups, retenção,
  limites e solução de problemas.
- [`docs/agents.md`](docs/agents.md): regras para agentes de LLM que usam as tools `wa_*`.
- [`docs/architecture.md`](docs/architecture.md): arquitetura, schema e contratos internos.
- [`docs/http-api.md`](docs/http-api.md): a API HTTP local.
- [`docs/adr/`](docs/adr/): registros de decisões de arquitetura.

## Como contribuir

Contribuições são bem-vindas. Leia o [`CONTRIBUTING.md`](CONTRIBUTING.md) antes de abrir
uma issue ou um pull request.

## Aviso

Este é um projeto não oficial. Ele não tem vínculo, aprovação ou ligação com o WhatsApp ou
com a Meta. A comunicação com o WhatsApp é feita pelo protocolo multi-device, usando a
biblioteca whatsmeow, e não por nenhuma API oficial. O uso automatizado do WhatsApp pode
levar à restrição ou ao banimento da conta, sem aviso. Use com o seu próprio número, para
uso pessoal, sem disparo em massa e sem automação que ninguém pediu. A responsabilidade
pelo uso é sua.

## Licença

[MIT](LICENSE).

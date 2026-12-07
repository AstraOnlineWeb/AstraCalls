# Changelog

Todas as mudanças relevantes do AstraCalls.

## v1.1.8 — 2026-12-07

Foco em **loja, automação e saúde da conta**: cadastro de produtos e coleções no catálogo,
pedidos com cobrança, card de produto completo só com o ID, **MCP com toda a API** (164+
ferramentas, grupos por `?toolsets=`, valores em `{amount, currency}`), webhooks no padrão
**Standard Webhooks**, **agendamento em qualquer envio** (`sendAt`), novos tipos de
mensagem, **gravação de vídeo das ligações**, avisos de **limite de aparelhos** e de
**confirmação de idade** no painel e, nas ligações, roster de atendentes, transferência
direcionada, consulta e fila.

### 🩺 Saúde da conta (painel)

- **Limite de aparelhos:** o painel mostra "N/4 aparelhos" e avisa com 4 (no limite) e acima
  de 4 — nesse caso o WhatsApp só toca **ligação recebida no celular**, então ela não chega
  ao AstraCalls. Também na API (`linkedDevices`, `warnings`) e no webhook `session_warning`.
- **Confirmação de idade (416 `u13_checkpoint`):** quando o WhatsApp bloqueia a conexão até
  o dono confirmar a idade, o painel explica o que fazer; a sessão **não é apagada** e
  reconecta sozinha (nova tentativa a cada 10 min).
- **Vigia de sessão parada ("zumbi"):** conectada mas sem receber nada por 60 min, reconecta
  sozinha (nunca durante ligação; no máximo 1×/hora). `WACALLS_ZOMBIE_SILENCE_MIN` ajusta
  (`off` desliga); webhook `session_health`.

### 🛍️ Catálogo e pedidos (conta Business)

- **Cadastrar e listar produtos** pela API, pelo mesmo fluxo do dono no app
  (`POST/GET /catalog/products`). O produto aparece no app e passa pela análise do WhatsApp;
  `GET /catalog/products/{id}` mostra a situação (`status_info`: APPROVED, PENDING...).
- Cria o catálogo da conta quando ainda não existe.
- **Coleções:** listar, criar, apagar e adicionar produto. **Carrinho** on/off.
  Ocultar produto e renomear coleção são experimentais.
- **Editar e apagar produto: experimentais** (o WhatsApp ainda recusa em parte das contas).
- **Pedidos:** o pedido do cliente chega no webhook (`order`); a loja aceita com
  `POST /orders/{id}/charge` (cobrança ligada ao pedido) e a confirmação do cliente chega
  como `orderUpdate`, completada pela cobrança citada quando o WhatsApp não repete os dados.
  `GET /orders` saiu (o WhatsApp não responde mais).
- **Card de produto nativo completo só com o `productId`:** foto, nome, descrição e preço
  vêm do catálogo da conta (antes chegava em branco sem esses campos).

### 🤖 MCP

- **Toda a API no MCP:** 164 ferramentas (catálogo, produtos, coleções, canais, status,
  comunidades, perfil, privacidade, agendamento, campanhas, controle de chamadas e webhooks).
- **`?toolsets=`** na URL do MCP expõe só os grupos pedidos: mensagens, extras, status,
  campanhas, loja, chamadas, grupos, contatos, webhooks, admin
  (ex.: `/mcp?toolsets=loja,mensagens`).
- **Dinheiro padronizado:** todo valor vai como `{amount, currency}` (decimal na unidade
  principal, ISO 4217) em `list_catalog`, `get_product`, `create_product`, `update_product`,
  `charge_order` e `send_pix`. O valor bruto do WhatsApp fica só em `priceAmount1000`.
- `send_pix` e `charge_order` (e os endpoints REST de Pix e cobrança) aceitam `currency`
  (padrão BRL) e recusam outra moeda com erro claro.

### 🔔 Webhooks

- **`signatureFormat: "standard-webhooks"`:** cabeçalhos `webhook-id`, `webhook-timestamp`,
  `webhook-signature` (v1, segredo `whsec_...`) e corpo `{type, timestamp, data}`. O mesmo
  `webhook-id` se mantém nas novas tentativas e no reenvio da fila de falhas. O formato
  padrão não mudou.
- **`ignoreFromMe`:** não entrega as mensagens enviadas pela própria conta (evita o agente
  responder a si mesmo).
- **Testar webhook** devolve o status e o corpo da resposta do receptor.

### 💬 Chatwoot

- **"Refletir mensagens enviadas pela API" passa a funcionar:** o WhatsApp não devolve
  cópia do que a própria API envia, então a nota não aparecia. Agora ela é criada no envio,
  com o título "🤖 Enviado pela API"; botões e listas viram um resumo legível.
- As notas espelhadas (API e aparelho) entram no **último ticket** do contato, mesmo
  resolvido, sem abrir conversa nova nem reabrir o ticket.
- **Chats restritos:** mensagem que o WhatsApp não entrega aos aparelhos conectados vira a
  nota "📵 Mensagem disponível só no celular" (antes sumia em silêncio) e o evento
  `message_unavailable` no webhook.

### 🔒 Segurança

- O ID da ligação (vindo de quem liga) é limpo antes de virar nome de arquivo da gravação
  (impede gravar fora da pasta).

### 📞 Ligações (atendentes)

- **Roster de atendentes** (`GET /calls/agents`) e **transferência direcionada** com o nome
  de quem transfere.
- **Fila FIFO:** transferência sem destino toca um atendente por vez; o atendimento fica
  travado em quem pegou (sem dois donos).
- **Consulta** (transferência atendida: fala com o colega antes de passar), **música de
  espera própria** por conta e **modo reload-safe** (recarregar a página não derruba a
  ligação). Consulta e fila: experimentais, ainda não validadas em ligação real.

### 💬 Mensagens

- **Agendar qualquer envio:** todo `POST /messages/*` aceita `sendAt` (ISO 8601 ou epoch) ou
  `delaySeconds`; responde `202` e envia na hora (mesma validação do envio imediato). Tenta
  por até 1 h se a sessão estiver fora; resultado no webhook `scheduled`. Listar, reagendar
  (`PATCH`) e cancelar em `/schedule`. Também no MCP (`sendAt` nas ferramentas de envio).
- **Novos tipos:** álbum de fotos/vídeos (`/messages/album`), pedir o número do contato
  (`/messages/request-phone`, útil com LID), pedir localização
  (`/messages/request-location`), texto de visualização única (`/messages/view-once-text`) e
  enquete em que o contato pode adicionar opção (`allowAddOption`).
- **Contato compartilhado do iPhone/Google** (vCard agrupado `item1.TEL`) chegava sem
  telefone; corrigido (usa também o `waid` quando o valor vem vazio).
- **Grupo com erro 421** (modo de endereçamento telefone/LID desatualizado): rebusca o grupo
  e reenvia uma vez, sozinho.
- **Figurinha com som** (`POST /messages/sound-sticker`, só conversa individual); imagem
  estática vira WebP animado de 1 quadro. Experimental.
- **Plataforma experimental para visualização única** (`WACALLS_UA_PLATFORM`,
  desligada por padrão): relatos indicam que anunciar Android/iOS faz o WhatsApp entregar
  view-once; há relatos de ban — use só em número descartável.

### 🎥 Gravação de vídeo das ligações

- `record_video` na config do Chatwoot (e interruptor no painel) grava também o vídeo das
  ligações. Formato em `record_video_format`: `contact` (vídeo do contato + áudio, padrão),
  `separate` (contato e atendente em arquivos separados) ou `side_by_side` (lado a lado,
  recodifica). Entrega como nota no Chatwoot (link acima de 35 MB) e no webhook `recording`
  (`videoUrl`, `videoBytes`, `videos`).
- Controle no servidor: `WACALLS_RECORDING_VIDEO=allow|off|on` (`GET /api/config` →
  `recordingVideo`). Todo ffmpeg da gravação roda com limite de memória e de tempo.

### 📹 Vídeo no painel

- Câmera ocupada ou que recusa 160x120 não derruba mais o vídeo da ligação (antes caía para
  só áudio e a tela ficava preta); a câmera abre no modo padrão e a imagem é reduzida no
  navegador.

### 🔧 CI

- Build da imagem (amd64 + arm64) nos runners Ubicloud, sem depender de artefatos do
  GitHub Actions.

## v1.1.7 — 2026-11-24

Foco em **anti-ban e notificações**: o celular volta a notificar com a API conectada, os
fluxos automáticos param de consultar o grupo a cada mensagem, e o whatsmeow foi atualizado
(16/11) com correções de estabilidade.

### ⚙️ Opções da conta (painel)

- Botão **Opções** na conta com dois interruptores: **Ler mensagens automaticamente** e
  **Sempre online**. API: `GET/PUT /api/sessions/{sid}/options`.
- **O celular volta a notificar:** com um dispositivo online o WhatsApp não notifica o
  celular. Agora, com "Sempre online" desligado (padrão), a conta fica online só 1 minuto a
  cada reforço de presença e volta para offline. Isso basta para evitar o aviso "Será
  desconectado hoje".
- Os flags `read_messages`/`always_online` da config do Chatwoot continuam valendo e ficam
  alinhados com as opções da conta.

### 🛡️ Anti-ban

- **Nome de grupo e de canal em cache** (6 h; erro fica 5 min) nos fluxos automáticos:
  Chatwoot, enquetes e visualização única. Antes, cada mensagem de grupo consultava o
  WhatsApp, o que levava à restrição da conta. Quando o grupo é renomeado, o cache é
  atualizado pelo próprio evento.
- A nova tentativa de envio em grupo só de admins consulta o grupo no máximo uma vez a cada
  5 min.

### 💬 Chatwoot

- **Origem do contato (#202):** link `wa.me` e busca do WhatsApp não aparecem mais como
  "veio de um anúncio". Só vira nota de anúncio quando há `ctwaClid` ou `sourceType: ad`;
  nos outros casos a nota mostra a origem ("📍 Origem: link do WhatsApp", "busca do
  WhatsApp"...).

### 👤 Contatos

- `GET /contacts/{jid}` devolve `isBusiness` e `verifiedName` (nome comercial verificado
  das contas WhatsApp Business).

### 🔧 whatsmeow 16/11

- Sincronização entre aparelhos mais robusta (não descarta atualizações nem sobrescreve
  chaves), reconexão sem atropelar desconexão, mais formatos de confirmação de leitura,
  mensagens que falham na descriptografia tratadas antes da confirmação, e cache de grupo
  corrigido.

## v1.1.6 — 2026-11-05

Aproveita os recursos novos do whatsmeow de 02/11: o vídeo começa a tocar antes de baixar
inteiro, e os erros de envio ficam claros (número sem WhatsApp, grupo só de admins). Traz
também a lista de bloqueados completa, conversas por LID com telefone e nome, histórico do
pareamento gravado e o SSE separado por conta e caixa. Inclui o **tutorial do n8n** com 10
fluxos prontos.

### 📤 Envio

- **Vídeo com streaming:** vídeo, PTV, status e envio pelo Chatwoot levam o *streaming
  sidecar*, então o vídeo começa a tocar enquanto baixa. Também passam a levar o
  `mediaKeyTimestamp`, cuja falta já fazia o áudio sumir no iPhone.
- **Número sem WhatsApp:** responde **422** com `code: not_on_whatsapp` (antes era um 500
  genérico).
- **Grupo só de admins:** responde **403** com `code: no_permission_in_group` sem mandar a
  mensagem. Antes de recusar, o grupo é consultado de novo, porque a informação guardada
  pode estar velha.
- **Disparos** não repetem 3 vezes um erro permanente, e o Chatwoot mostra o motivo em texto
  amigável.
- **Sessão unificada** a cada conexão, como faz o WhatsApp Web
  (`WACALLS_UNIFIED_SESSION_MINUTES`, padrão 5; `0` desliga).

### 🚫 Bloqueados

- `GET /blocklist` devolve `items` (`jid`, `lid`, `phone`, `active`) e o `dhash`. Com
  `?dhash=` só devolve a lista quando ela mudou.
- Bloquear/desbloquear corrige o 9º dígito do número antes de enviar ao WhatsApp, como já é
  feito no envio.

### 💬 Conversas e histórico

- **Conversa por LID** sai com o telefone e o nome do contato: `/chats` junta as conversas do
  mesmo contato, e `/chats/{jid}/messages` busca pelo telefone e pelo LID. Sem `limit`,
  `/chats` devolve até 500 conversas (antes 100).
- **Histórico do pareamento gravado:** as conversas que o WhatsApp manda ao parear (e no
  import sob demanda) agora ficam no histórico. Antes só iam para o Chatwoot.

### 🔒 Eventos (SSE) por conta e caixa

- Chamadas (`call-list`, `call-status`, `call-ended`) e a lista de sessões chegam só para a
  conta e a caixa donas. Antes, widgets de outras contas viam números e sessões alheias.
- QR e estado do pareamento vão para o painel e para a conta/caixa da sessão.
- Filtro por caixa: `?inboxIds=1,2` em `/api/events`. O token de widget com caixa fixa só
  opera chamadas da própria conta/caixa.

### 📚 n8n

- **Tutorial passo a passo** em [`guias/n8n.md`](guias/n8n.md), com **10 fluxos de exemplo**
  prontos para importar: fora do horário, menu com botões, agendamento, atendente de IA,
  enquete, boas-vindas no grupo, disparo de ligações, validar lista, lembrete diário e
  alerta de desconexão.

## v1.1.5 — 2026-11-03

Versão **urgente de conexão**: desde 02/11 o WhatsApp recusa clientes com versão antiga
(`Client outdated (405)`) e a sessão não volta depois de um reinício ou queda. Esta versão
atualiza o protocolo e evita a desconexão. **Atualize antes de reiniciar o servidor.** Traz
também o **servidor MCP** para agentes de IA e várias correções da telefonia SIP com PABX
(Asterisk/3CX).

### 🔌 Conexão

- **whatsmeow de 02/11/2026** (protocolo `2.3000.1052556849`): corrige o
  `Client outdated (405)`. As sessões reconectam sem novo QR code.
- Lista de bloqueados (`GET /blocklist`) adaptada ao novo formato do WhatsApp (LID + telefone);
  devolve o telefone quando disponível.

### 🤖 MCP — agentes de IA

- **Servidor MCP embutido** (`/api/mcp`, Streamable HTTP) com 44 ferramentas: enviar
  mensagens, ler e buscar conversas, ligar, contatos, grupos, comunidades, limite de
  envio/restrição e `api_request`. Conecta Claude, ChatGPT, Cursor, n8n e outros.
- **Chaves MCP por sessão** (até 20), criadas pelo botão **MCP** do painel ou por
  `/api/sessions/{sid}/mcp-keys`: o agente enxerga só aquele número, sem acesso a parear,
  desconectar, webhooks, Chatwoot ou SIP. Opção **somente leitura**. A chave aparece uma
  única vez e pode ser revogada; conecta em `/mcp` (Bearer) ou `/mcp/{chave}`.
- A API key também é aceita em `Authorization: Bearer`.

### ☎️ Telefonia SIP

- **Auth ID (3CX):** campo opcional "Usuário de autenticação" no registro em PABX externo,
  separado do ramal (`authUser` em `/sip-ext`).
- **Várias sessões no mesmo PABX:** o cabeçalho `X-AstraCalls-Ramal` no INVITE escolhe por
  qual número de WhatsApp a ligação sai (no Asterisk, `PJSIP_HEADER(add,...)` no `Dial`).
- **Recusa no ramal encerra no WhatsApp:** 486/603 do ramal agora recusa a chamada no
  WhatsApp; antes o ramal parava de tocar e o celular de quem ligou seguia chamando.
- **Liga de volta e cai em ~30 s:** o re-INVITE do PABX na chamada recebida era tratado como
  ligação nova, discava para quem ligou e derrubava a chamada.
- **Painel e widget param de tocar** quando o ramal atende (antes ficavam em "tocando" e o
  Atender dava `call cannot be accepted in state active`).
- **DID no Asterisk:** com o registro em Contact `s@host`, a ligação do WhatsApp passa a
  chegar com o número da sessão como DID, permitindo separar as linhas no dialplan.

### 🐞 Correções

- **Áudio mudo do contato:** quando o aceite da chamada trazia outra chave, a chave de
  recepção era sobrescrita e o áudio de quem ligou virava silêncio. Agora o fim de cada
  chamada registra um resumo de mídia (pacotes, erros SRTP, nível do áudio) para diagnóstico.
- **Chatwoot com mesma conta em instalações diferentes:** widget e botão de ligar não se
  misturam mais entre dois Chatwoot com o mesmo número de conta.
- Painel: a tela da chave MCP não estoura a largura do modal.

## v1.1.4 — 2026-10-24

Versão de **segurança**: atualiza o Go, o gateway SIP e as bibliotecas de rede para fechar
todas as vulnerabilidades conhecidas nos pacotes do AstraCalls. Recomendada para todos,
principalmente para quem usa a telefonia SIP com a porta exposta na internet.

### 🔒 Segurança

- **Go 1.26.10** (antes 1.26.4): corrige 20 vulnerabilidades da biblioteca padrão
  alcançáveis pelo AstraCalls — HTTP/1 e HTTP/2 (`net/http`), TLS e certificados
  (`crypto/tls`, `crypto/x509`), cabeçalhos MIME, `net/url`, `encoding/xml` e `encoding/asn1`.
- **Gateway SIP (sipgo 1.4.3):** corrige duas falhas que permitiam derrubar o serviço com
  pacotes SIP malformados (`Content-Length` e frames WebSocket sem validação).
- **golang.org/x/net 0.60** e **golang.org/x/crypto 0.57**: correções de HTTP/2 e criptografia.
- **Painel:** dependências de build atualizadas (vite, postcss, nanoid).
- Resultado: `govulncheck` e `npm audit` sem nenhuma vulnerabilidade.

## v1.1.3 — 2026-10-23

A versão da **telefonia SIP** e dos **webhooks múltiplos**: o PABX passa a falar com o
WhatsApp nos dois sentidos com áudio limpo, a chamada SIP pode ser atendida pelo agente de
voz (IA) e transferida para um atendente, e cada sessão aceita vários webhooks com filtros
próprios, configuráveis pelo painel. Também traz a cobrança Pix nativa, status de grupo,
catálogo, Meta AI e "marcar todos" nos grupos, além de **prevenção de bloqueio**: consulta
do limite de conversas novas do WhatsApp, aparelho vinculado discreto e menos consultas ao
WhatsApp.

### 🔗 Webhooks

- **Vários webhooks por sessão** (até 10), cada um com URL, secret, filtro de eventos e
  "ignorar grupos" próprios. Rotas `GET/POST /webhooks`, `PUT/DELETE /webhooks/{wid}` e
  `POST /webhooks/{wid}/test` (envia um evento `test` e devolve o HTTP recebido).
- **Ignorar grupos** (`ignoreGroups`): não entrega nenhum evento de conversa de grupo
  (mensagens, confirmações, reações, participantes).
- **Entrega independente:** um webhook fora do ar não trava os outros (circuito por
  webhook); a fila de falhas (DLQ) informa o `webhookId` e o reativar aceita `?webhookId=`.
- **Painel:** botão **Webhook** em toda sessão, com lista, adicionar, editar, remover,
  testar e reativar.
- A rota antiga `/webhook` continua igual e opera no webhook principal (`default`).

### ☎️ Telefonia SIP (PABX ↔ WhatsApp)

- **Modo agente:** a ligação que chega no ramal SIP vira uma chamada recebida comum
  (evento `incoming` com `source: "sip"`), atendida pelo agente de voz via WS pcm16, com
  DTMF e barge-in (`{"type":"clear"}`). Configuração por sessão em `/sip-agent`
  (`originate`, `agent` ou `auto`) e seletor no painel.
- **Transferência para atendente:** `/transfer`, `/pickup`, `/hold` e `/resume` valem para
  chamadas SIP. A IA solta a ligação, o cliente ouve música de espera e o atendente assume
  por WebRTC ou WS. Se o WebRTC do atendente não conectar, a chamada volta para a espera
  em vez de cair.
- **Conector SIP (`sipconnector`):** serviço separado na mesma imagem que liga qualquer
  PABX IP ao AstraChat com a mesma API de chamadas — linhas por caixa, ramal por
  atendente, entrada e saída, WebRTC PCMU, IA pelo WS, transferência por REFER e ID de
  autenticação separado do ramal (3CX).
- Registro estável no PABX: CSeq crescente, keep-alive, renovação no prazo concedido e
  binding listado no 200 do REGISTER (3CX).

### 💸 Mensagens e grupos

- **Cobrança Pix nativa:** `/messages/pix` com `style: "charge"` envia o cartão de cobrança
  do WhatsApp com itens, total e botão Pagar.
- **Status do grupo:** `POST /groups/{gid}/status` (texto com cor ou imagem).
- **Catálogo:** `POST /messages/catalog` e botão `cta_catalog` no carrossel e no interativo.
- **Meta AI:** `POST /meta-ai` pergunta à Meta AI pela conta conectada, com resposta
  opcional no chat. Depende de a conta ter a Meta AI liberada no celular.
- **Marcar todos:** `mentionAll: true` (ou `mentions: ["all"]`) marca o grupo inteiro sem
  listar nomes; `@todos`/`@everyone` no texto (API ou Chatwoot) também funciona.

### 🛡️ Prevenção de bloqueio

- **Limite de conversas novas (message capping):** `GET /sessions/{sid}/capping` mostra a
  cota de conversas novas do ciclo, quanto já foi usado, quando renova e o status
  (`NONE`, `FIRST_WARNING`, `SECOND_WARNING`, `CAPPED`). Também aparece no
  `restriction-status`. Mudança de status dispara o webhook `message_capping` e, em aviso
  ou travado, um alerta no Chatwoot.
- **Aparelho vinculado discreto:** o dispositivo deixa de aparecer como "whatsmeow" em
  Dispositivos conectados e passa a se apresentar como WhatsApp Web (Chrome/Windows).
  Configurável por `WACALLS_DEVICE_NAME` e `WACALLS_DEVICE_BROWSER`; vale para pareamentos novos.
- **Menos consultas ao WhatsApp:** a foto de perfil do contato/grupo fica em cache por
  6 h (inclusive "sem foto"/"foto escondida"), em vez de ser consultada a cada mensagem.

### 🐞 Correções

- **SIP — sem áudio do PABX:** na chamada WhatsApp → ramal o áudio do PABX era descartado
  e o cliente do WhatsApp não ouvia o atendente.
- **SIP — "ring" ao fundo no ramal:** o áudio para o PABX saía em rajadas irregulares;
  agora sai ritmado em 20 ms nas duas direções.
- **SIP — autenticação:** o INVITE para o ramal no PABX responde ao desafio 401/407;
  INVITE de IP diferente do REGISTER exige senha; sessão certa com vários ramais no mesmo
  PABX; BYE conferido pelo diálogo; proxy de saída como próximo salto.
- **SIP — chamada de saída do PABX** usa diálogo correto (To-tag, Contact, ACK, BYE), caller
  ID com o telefone em vez do LID, e o PABX para de tocar quando outro cliente atende.
- **Nota de voz no iPhone:** áudio enviado pela API/Chatwoot parava de tocar no iPhone;
  agora sobe como nota de voz (ptt), igual ao celular.
- **Chamada fantasma:** erro interno ao receber uma ligação não deixa mais a chamada presa
  ocupando vaga do limite.
- **Encerrar/recusar chamada** com nova tentativa quando a conexão está reconectando (o
  outro lado ficava tocando).
- **Presença após parear:** reenviada com o nome real assim que a sincronização termina.
- **Ticket vazio com o próprio número no Chatwoot:** mensagens internas do celular da
  conta (resposta a pedido de reenvio, chaves, sync após parear) abriam conversa sem
  conteúdo. Agora são ignoradas e nenhuma conversa é aberta sem algo a postar.

## v1.1.2 — 2026-10-15

A versão dos **formulários nativos do WhatsApp Business**, das **comunidades** e da
**supervisão de chamadas**: espiar a ligação em tempo real, ajustar o volume e silenciar o
toque. Também traz o compartilhamento do histórico do grupo, a descoberta automática do IP
público e uma revisão completa da API contra a documentação (Swagger), com correções de
identidade (telefone × LID).

### 📋 Formulários nativos do WhatsApp Business

- `POST /messages/native-form` `{ to, flowId, body?, cta?, data? }`: envia o **formulário
  nativo** criado no app Business (Ferramentas comerciais → Formulários). Abre dentro do
  WhatsApp do cliente, sem link externo. Pela API dá para controlar o texto, o botão e
  quais campos do modelo aparecem.
- **Resposta capturada:** quando o cliente envia, a resposta vira texto legível
  ("📋 Formulário respondido — Nome: …") no Chatwoot e dispara o webhook `form_response`
  com `source: "native"` e todos os campos.
- `GET /native-forms`: lista os formulários da conta com o **ID** de cada um.
- **Painel:** botão **Formulários** na sessão abre um pop-up com os formulários, o ID
  pronto para copiar e um exemplo de envio.
- Observação: o formulário precisa ser criado pela **mesma conta** que envia, e só
  aparece na lista depois de enviado uma vez pelo celular (o WhatsApp não sincroniza a
  lista com aparelhos vinculados). Funciona só em conversa individual.

### 🏘️ Comunidades

- `POST /communities`: cria a comunidade (o grupo de avisos vem junto).
- `GET /communities` e `GET /communities/{cid}`: lista as comunidades e mostra os grupos
  de cada uma.
- `POST /communities/{cid}/groups`: cria um grupo já dentro da comunidade.
- `POST /communities/{cid}/groups/link` e `/unlink`: vincula ou desvincula grupos
  existentes (resultado por grupo, conferido com o WhatsApp).
- `GET /communities/{cid}/participants` e `POST /communities/{cid}/participants/add`:
  membros de toda a comunidade e adição de novos membros.
- Os grupos passam a informar `isCommunity`, `parentJid` e `isAnnouncementGroup`.

### 🎧 Supervisão de chamadas

- **Espiar a chamada:** `POST /calls/{id}/spy` (WebRTC só de escuta) ou
  `GET /calls/{id}/spy/ws` (PCM16). O supervisor ouve os dois lados em tempo real, sem
  entrar na ligação. Evento SSE `call-action` `kind=spy`.
- **Volume:** `POST /calls/{id}/volume` `{ level 0..3 | percent }` ajusta o volume do
  cliente no servidor (vale para WebRTC, WebSocket e SIP).
- **Silenciar o toque:** `POST /calls/{id}/silence` silencia o toque do pop-up sem
  recusar a chamada.
- **Widget do Chatwoot:** botão de silenciar o toque, controle de volume (0–200%) e aviso
  "Supervisor ouvindo".

### 👥 Grupos

- **Compartilhar histórico com quem entrou:** `POST /groups/{gid}/history/share` ou
  `shareHistory` no add de participantes. Depende de o WhatsApp liberar o recurso para a
  conta; quando ele recusa, a API devolve 409 com o motivo.
- Adicionar, remover, promover, rebaixar e aprovar pedido agora aceitam o número **com
  ou sem o 9º dígito**.

### 🌐 Rede

- `WACALLS_PUBLIC_IP=auto` passa a descobrir o **IP público real** da VPS (interface,
  STUN e serviços HTTPS, nessa ordem). Não é mais preciso fixar o IP à mão. O
  `GET /api/config` mostra `publicIp` e `publicIpSource`.

### 🛠️ Correções

- **Telefone em vez de LID:** `/contacts/check`, `/contacts`, `/contacts/{jid}`,
  participantes de grupo (`id`, `pn`) e dono do grupo (`owner`) voltam a trazer o
  telefone. O LID vem num campo próprio (`lid`, `ownerLid`).
- **Envio que "sumia":** número brasileiro de 13 dígitos com mapeamento antigo saía sem
  chegar ao destinatário, mesmo com a API dizendo sucesso. Agora o número é conferido no
  WhatsApp antes do envio.
- `/contacts/{jid}` com número de 13 dígitos não dá mais 404.
- `/profile/qr` devolve o link completo (`https://wa.me/qr/...`) e o `code`.
- `PUT /privacy` e `/privacy/status` respondem no mesmo formato (camelCase) do
  `GET /privacy`.
- `POST /chatwoot` não devolve mais o token da conta na resposta.
- `POST /calls` aceita `duration_ms` como texto (n8n).

### 📚 Documentação (Swagger)

- Revisão completa: **todas as 179 rotas** conferidas contra o código, com schemas de
  resposta, campos e erros que faltavam. Rotas novas documentadas, incluindo
  `messages/event`, `calls/{id}/mute`, `calls/{id}/hand` e as de widget.

## v1.1.1 — 2026-10-09

A versão da **chamada em GRUPO**: ligar para um grupo do WhatsApp (áudio e vídeo) pelo
painel, pelo widget do Chatwoot ou direto pela API, com o atendente ouvindo o mix de
todos e falando pelo navegador. Também entram **mute e mão levantada** na chamada 1:1,
**detecção de shadow-ban (463)**, **proxy no registro SIP**, melhorias nos **grupos**
pedidas pelo AstraChat e uma rodada de correções em ligações e no Chatwoot.

### 📞 Chamada em GRUPO (áudio + vídeo) — experimental, atrás de flag

Liga-se a flag com `WACALLS_GROUP_CALLS=1` (uma chamada de grupo por conta por vez;
limite de participantes é o do WhatsApp, 32).

- **Ligar para um grupo existente:** `POST /calls/group` com `{ "groupJid", "video" }`
  resolve os membros e o celular mostra "chamada do grupo X". Também aceita lista
  ad-hoc `{ "numbers": [...] }`. `POST /calls/group/end` encerra.
- **Áudio pelo navegador:** `GET /calls/group/ws` (subprotocolo `pcm16`, mesmo contrato
  do WS 1:1): downlink é o **mix de todos**, uplink é o microfone do atendente.
- **Vídeo em grupo:** `GET /calls/group/video-ws` (subprotocolo `h264-group`): um tile
  por participante, câmera do atendente para todos, pedido de keyframe, estado da
  câmera, **orientação automática** (rotação informada pelo aparelho) e aviso de quem
  saiu. `GET /calls/group/roster` rotula os tiles com número + nome em vez do `@lid`.
- **Painel:** card de chamada em grupo (ouvir/falar, câmera, tiles de vídeo com botão
  de girar). **Widget do Chatwoot:** botões "ligar para o grupo" (áudio e vídeo) na
  conversa de grupo; `GET /api/chatwoot/resolve` devolve `group`, `group_jid` e
  `group_calls`. `GET /api/config` expõe `groupCalls`.
- Por baixo: control plane do WhatsApp (offer `group_info`, roster por `group_update`,
  chave de epoch rotacionada a cada entrada via `enc_rekey`), relay de grupo por DTLS
  direto, mixer de áudio, SRTCP (SR/SDES/PLI) e demux de vídeo por participante.

### 🎙️ Chamada 1:1 — mute e mão levantada

- `POST /calls/{id}/mute` `{ "muted": true|false }`: o "microfone desligado" aparece no
  outro lado; o mute do interlocutor chega como evento SSE `call-action` e webhook
  `call_peer_mute`.
- `POST /calls/{id}/hand` `{ "raised": true|false }`: mão levantada (evento
  `call_hand_raise`).
- **Orientação automática da câmera** também no 1:1: o evento `video-state` traz
  `peerOrientation` (0..3) e o painel/widget giram o vídeo do cliente sozinhos.

### 🛡️ Shadow-ban / restrição de alcance (463)

- O gateway passa a tratar o aviso de **time-lock** do WhatsApp: guarda o estado,
  dispara webhook `restriction` e alerta uma vez no Chatwoot, com o prazo quando houver.
- `GET /sessions/{sid}/restriction-status[?peer=<telefone>]`: último estado conhecido e,
  com `peer`, se temos LID + token de privacidade daquele contato (diagnóstico do 463).
- O par PN↔LID passa a ser gravado ao resolver pelo `IsOnWhatsApp`, o que faz o token
  de privacidade funcionar e evita o 463 no envio.

### 👥 Grupos (pedidos do AstraChat)

- `GET /groups/{gid}/participants` devolve **nome** (`name`/`pushName`), `phone`, `lid` e
  `admin` de cada participante; o nome da própria conta vem do perfil.
- **Menção automática no envio para grupo:** `@<número>` no texto/legenda vira menção
  real (`mentionedJid` com PN e LID) sem precisar mandar `mentions`. Vale para texto,
  imagem, vídeo e documento, e também para o que sai do Chatwoot.
- **Autor em grupos no Chatwoot:** mensagens de grupo chegam com `content_attributes`
  `wa_participant`, `wa_participant_phone`, `wa_participant_lid` e `wa_participant_name`.

### ☎️ SIP

- **Proxy (outbound proxy)** no registro em PBX externo (modelo 2): separa o servidor do
  domínio, necessário para FreePBX e troncos hospedados. Campo no painel e em `/sip-ext`.
- OpenAPI documenta a parte SIP (status, modelo 1 e modelo 2 com proxy).

### 💬 Mensagens

- `botForwardedMessage` é desembrulhado e `AIRichResponseMessage` vira texto normal no
  webhook e no Chatwoot (antes sumiam como "mídia sem tipo").

### 🐞 Correções

- **Chatwoot — contato/conversa duplicados pelo 9º dígito BR:** o contato é reencontrado
  também na outra forma do celular e canonicalizado por inteiro (telefone, identifier e
  `wacalls_chat_id`), só quando há divergência real.
- **Áudio virando ruído em videochamada:** o MLow embrulhado em container multi-frame
  (DTX) agora é desembrulhado antes de decodificar.
- **Áudio e vídeo no mesmo relógio por chamada** (MediaClock ancorado no 1º pacote de
  áudio) — menos dessincronia na videochamada 1:1.
- **Pareamento por código** falhava com `400 bad-request`: o nome do dispositivo precisa
  ter o formato "Navegador (SO)".
- **Chamada em grupo:** a 2ª chamada seguida deixava o participante preso em
  "conectando" (estado da anterior não era zerado); o 3º participante entrava com
  áudio/vídeo embaralhado (rotação do epoch); joiner tardio não era decodificado; erro
  411 quando nossos outros devices não iam no offer; crash do gateway no vídeo (keying
  SRTP vazio, agora com recover).
- **Convite de chamada em grupo recebido por um número que também é sessão do gateway**
  era tratado como ligação 1:1 (preaccept, evento `incoming` e reject por timeout em nome
  do participante), derrubando a entrada dele pelo celular. Agora é ignorado no 1:1.
- README reescrito com tudo que existe hoje.

## v1.1.0 — 2026-10-02

Rodada grande de funcionalidades: **carrossel**, **formulário (webview)**, **mensagem
que some após leitura**, **disparo em massa de ligações de VÍDEO**, **importar
histórico sob demanda**, **áudio de chamada muito melhor (MLow 16k)** e a **versão do
build no painel** — além de correções importantes em ligações e botões.

### 🆕 Mensagens interativas & formulários

- **Carrossel de cards:** `POST /messages/carousel` — vários cards com imagem, título,
  texto e botões.
- **Formulário dentro do WhatsApp (webview):** `POST /messages/form` — botão que abre
  um formulário em tela cheia dentro do app (campos texto/email/tel/select etc.). As
  respostas caem no Chatwoot como mensagem do cliente + webhook `form_response`. Rotas
  públicas `GET/POST /forms/{token}` (token HMAC como capability, sem API key).
- **Resposta de botão/lista/carrossel:** o **toque** do interlocutor agora vira a
  **escolha dele** (texto) no webhook e no Chatwoot — antes caía como "unknown".

### 🔇 Mensagem que some depois de lida

- `POST /messages/disappearing` — texto que desaparece X segundos **após o destinatário
  ler** (afterReadDuration), diferente do temporário normal. Bom para senha/código.

### 📞 Ligações em massa de VÍDEO + áudio melhor

- **Disparo de ligação de VÍDEO:** `POST /broadcast` com `video:true` — liga em vídeo e
  **toca um arquivo gravado** na chamada (decodifica em H.264 e injeta). Preserva a
  **proporção** (vertical fica vertical), **qualidade ajustável** (`video_max`,
  `video_bitrate`, `video_fps`) e **pacing** para não congelar.
- **Áudio da chamada muito melhor (MLow):** de 6kbps → **16kbps + complexity 9 + FEC**
  (voz bem mais limpa) em chamadas de áudio. Em **videochamada**, o áudio fica enxuto
  automaticamente para não roubar banda do vídeo (áudio e vídeo dividem o canal).
  _Obs.: a qualidade de vídeo na chamada é limitada pela banda do relay (~50-60kbps) —
  para vídeo nítido, use vídeo-mensagem._

### 📥 Chatwoot — importar histórico sob demanda

- `POST /sessions/{sid}/chatwoot/import-history` — importa o histórico do WhatsApp para o
  Chatwoot **com a sessão já conectada** (antes só vinha no pareamento do dispositivo).

### 🏷️ Painel

- Mostra o **canal do build** (develop / vX.Y.Z) ao lado da logo; o commit aparece no
  tooltip. Exposto também em `GET /api/config` (`version`/`commit`).

### 🐞 Correções

- **Ligação recebida não cria mais "contato lixo":** o telefone do chamador vai com o
  **número real (E.164)** ou **vazio** — nunca o LID cru. Usa o `caller_pn` do offer
  para identificar o chamador (menos "desconhecido").
- **Ligação de saída que "não tocava":** o destino era resolvido por um LID stale/errado;
  agora resolve pelo **IsOnWhatsApp** (LID correto).
- **Botão em grupo não "marca geral":** em grupo, o botão de resposta vira um link
  `wa.me` que abre o privado, em vez de postar para o grupo inteiro.

## v1.0.2 — 2026-09-25

Rodada de API de mensagens: **botões/listas interativas** que entregam de verdade,
**agendamento**, **encaminhar**, **busca**, **webhook assinado**, envio idempotente
e mais robustez no envio.

### 🔘 Mensagens interativas (novo)

- **Botões que renderizam no WhatsApp** (número não-oficial): `POST /messages/interactive`
  (CTA — abrir URL, copiar código, ligar, resposta rápida), `POST /messages/buttons`
  (botões de resposta, até 3) e `POST /messages/list` (menu de lista). Usa o formato
  native flow com o stanza correto que faz o WhatsApp entregar/exibir. *A lista só
  renderiza no aplicativo do celular — no WhatsApp Web ela pede "use o celular"
  (limitação do Web).* Para botão com garantia total, a API oficial (coexistência)
  segue sendo o caminho.

### 💬 Envio & mensagens (novo)

- **Envio idempotente:** `GET /messages/new-message-id` gera um id, e o envio aceita
  um `id` do cliente (header `X-Message-ID` ou `?id=`) em **todos** os endpoints —
  reenviar com o mesmo id **não duplica** a mensagem (ótimo para retry).
- **Agendamento (`send_at`):** `POST /schedule` agenda texto/imagem para o futuro;
  `GET /schedule` lista e `DELETE /schedule/{id}` cancela. Persiste (sobrevive a
  restart) e um worker envia na hora marcada.
- **Encaminhar:** `POST /messages/forward {to, messageId}` encaminha uma mensagem
  do histórico (inclusive mídia), marcada como encaminhada.
- **Busca:** `GET /messages/search?q=&chatId=` procura no histórico de mensagens.
- **Nota de vídeo (PTV):** `POST /messages/ptv` envia o "balãozinho" de vídeo redondo.

### 🔒 Webhook

- **Assinatura HMAC-SHA256:** configure um `secret` no `POST /webhook` e cada
  entrega leva o header `X-Webhook-Signature: sha256=…` para o consumidor verificar
  a autenticidade. O `GET` não devolve o segredo em claro.
- **Filtro de eventos:** `POST /webhook {events:[...]}` entrega só os tipos de
  evento assinados (vazio = todos), reduzindo ruído.

### 🛠️ Robustez de envio

- **Correção do 9º dígito (LID) em TODOS os envios diretos.** Antes só o caminho do
  Chatwoot resolvia o LID; agora os endpoints de envio da API também reenviam
  corretamente quando o servidor retorna "no LID found" (comum no 9º dígito BR).

## v1.0.1 — 2026-09-25

Correção pontual no vídeo recebido.

### 📹 Vídeo

- **Câmera do cliente não fica mais preta no painel.** O vídeo do peer só era
  exibido quando o WhatsApp mandava a sinalização `<video state=1>` — o que nem
  sempre acontece (vídeo desde o início da chamada, ou sinal fora do caminho
  tratado). Nesses casos o vídeo do cliente chegava e era decodificado, mas o
  painel não o exibia (ficava preto), embora o operador aparecesse normalmente
  para o cliente. Agora, assim que chegam **frames de vídeo reais** do peer, o
  painel passa a exibir a câmera dele — sem depender apenas da sinalização.

## v1.0.0 — 2026-09-25

Primeira versão estável. 🎉 Rodada grande de confiabilidade de chamada (não cair
aos ~20s, recusa que para o telefone, religar vídeo), **disparo em massa**,
**entrega confiável de webhook**, **observabilidade**, **anti-SSRF** e transporte
de chamada **auto/WebSocket** que conecta mesmo atrás de firewall.

### ☎️ Chamadas — confiabilidade

- **Consent freshness (RFC 7675).** A chamada WebRTC **não cai mais sozinha por
  volta dos ~20s**: o keepalive do relay renova o consent com STUN Binding
  periódico (período base 5s, randomizado 4–6s conforme a RFC). Antes o WhatsApp
  derrubava a mídia mesmo com áudio fluindo.
- **Recusa (`/reject`) para o telefone de quem ligou.** O `<reject>` passou a
  levar `count="0"` **e** `from=ownID` (alinhado ao `RejectCall` do whatsmeow) —
  antes o aparelho do chamador continuava tocando até o timeout.
- **Chamada recebida não cai sozinha antes de atender.** Um dispositivo secundário
  `@hosted.lid` da própria conta que responde `uncallable` não derruba mais a
  chamada — os controles Atender/Recusar continuam disponíveis. (#27 / #28)
- **Timeout de toque.** Chamada de entrada que nunca recebe o encerramento expira
  sozinha, sem prender a vaga da sessão.

### 📹 Vídeo

- **Religar a câmera no meio da chamada funciona.** Desligar e ligar o vídeo de
  novo agora envia `<video state=1>` (em vez de um novo pedido de upgrade), então
  a câmera reativa no aparelho do cliente.

### 📞 Transporte de chamada (áudio no navegador)

- **Fallback automático WebRTC → WebSocket** (modo `auto`, padrão): se o WebRTC não
  fecha (ex.: UDP bloqueado por firewall), cai para WebSocket automaticamente — a
  chamada conecta **sem precisar abrir portas**.
- **`WACALLS_DEFAULT_TRANSPORT`**: fixa o transporte por instância
  (`websocket` | `webrtc` | `auto`).
- **WebSocket no widget de chamada do Chatwoot** (áudio full-duplex, sem depender
  de UDP).
- **`no-cache` no `index.html`** do painel: o navegador sempre carrega a última
  versão publicada.

### 💬 Envio & mensagens

- **Correção do 9º dígito BR / erro `no LID found`.** Resolve o JID canônico
  (via `IsOnWhatsApp`), grava o mapeamento **PN↔LID** e reenvia pelo PN —
  mensagens que falhavam/duplicavam passam a entregar corretamente.
- **O webhook do Chatwoot não engole mais falha de envio:** responde **502**
  quando o WhatsApp recusa (antes retornava 200 em qualquer caso).
- **`POST /messages/event`** (envia mensagem de evento) e a flag
  `astracall_rich_sent` para o Chatwoot **não reenviar** mensagem rica já enviada
  pela API.
- **`quotedMessageId` / `quotedParticipant`** expostos no evento de mensagem do
  webhook (inclusive em grupos).

### 📢 Disparo em massa (novo)

- **`POST /blast`**: campanha de texto ou imagem com **pacing anti-ban** (worker
  sequencial, delay + jitter aleatório entre envios, retry por destinatário e
  cancelamento). Endpoints de status, listagem e cancelamento.

### 🔁 Entrega confiável de webhook (novo)

- **Retry com backoff**, **circuit breaker** por sessão, **DLQ** (dead-letter
  queue) consultável e **replay** por endpoint. Payload e headers idênticos — nada
  muda para quem consome (ex.: AstraChat).

### 📊 Observabilidade (novo)

- **`GET /livez`, `/readyz`, `/metrics`** (formato Prometheus, sem dependência
  nova): número de sessões carregadas, itens em DLQ e uptime.

### 🔒 Segurança

- **Guarda anti-SSRF** no download de mídia por URL do usuário (bloqueia IPs
  internos/privados; isenta o `data_url` do próprio Chatwoot).

### 🐳 Infra / CI

- Tag da imagem com prefixo **`v`** (`type=ref,event=tag`) e publicação de
  **`:latest`** nas tags `v*`; build multi-arch (amd64 + arm64) nativo por
  arquitetura.

## v0.0.9 — 2026-09-09

Correções de confiabilidade nas chamadas (recusa e encerramento) e imagem
Docker **multi-arquitetura** (amd64 + arm64).

### ☎️ Chamadas

- **Recusa (`/reject`) confiável.** O endpoint agora responde **404** quando o
  `callId` não existe / a chamada já encerrou, e **409** quando o WhatsApp recusa
  a operação — em vez de responder **200 em qualquer caso**. O cliente passa a
  distinguir "recusei de verdade" de "id errado". O `callId` é o mesmo dos eventos
  `incoming`/`call-list`.
- **Encerramento confiável quando a chamada é atendida ou encerrada em outro
  aparelho** (ex.: o próprio celular). O WhatsApp às vezes envia o
  `<terminate>`/`<reject>` junto com outros nós, o que caía como evento
  "desconhecido" e era **ignorado** — a chamada nunca encerrava. Isso deixava o
  **toque preso** nos atendentes e a **vaga da chamada presa**, esgotando o limite
  e fazendo novas chamadas serem **recusadas automaticamente**. Agora é tratado
  como encerramento: avisa **todos** os atendentes (`call-ended`) e **libera a
  vaga**.

### 🐳 Imagem & infraestrutura

- **Imagem Docker multi-arquitetura: `linux/amd64` + `linux/arm64`.** Roda também
  em servidores ARM (AWS Graviton, Ampere/Oracle Cloud, etc.), não só x86.
- Build multi-arch automatizado por CI, com build **nativo por arquitetura** (sem
  emulação).

## v0.0.8 — 2026-09-02

Chamadas por **SIP/PBX** (tronco e ramal, áudio bidirecional), correção de
vazamento de chamadas entre contas no multi-conta, token de widget por conta
para não expor a chave-mestra, notas de voz com waveform, download de mídia
recebida e citações/menções no envio.

### ☎️ Chamadas por SIP / PBX (novo)

- **Gateway SIP** (servidor Go na porta 5060 UDP/TCP) integrando tronco/PBX ↔
  WhatsApp por sessão, com **áudio bidirecional** (ponte RTP G.711 u-law 8kHz ↔
  PCM 16kHz do WhatsApp) e autenticação **Digest MD5** no REGISTER.
  - **Modelo 1 — o PBX registra no AstraCalls:** o painel mostra usuário/senha/
    servidor por sessão; o cliente cria um tronco no Asterisk/FreePBX. SIP→WhatsApp
    disca o número pelo WhatsApp (200 OK só quando a chamada conecta); WhatsApp→SIP
    toca no PBX/softphone registrado.
  - **Modelo 2 — o AstraCalls registra num PBX externo (UAC):** campos de host/
    porta/usuário/senha e ramal de destino no painel, REGISTER + re-REGISTER
    automático, desafio Digest e **status do registro** (Registrando/Registrado/
    Falhou) na tela.
- **Robustez:** RTP em faixa de portas fixa (funciona atrás do Docker Swarm/NAT);
  tratamento de `Expires: 0` (desregistro) e **expiração de registro** — um PBX
  que cai não deixa mais registro fantasma que derrubaria chamadas reais de entrada.

### 💬 Chatwoot & multi-conta

- **Correção de vazamento entre contas nos eventos.** Conexões de eventos (SSE)
  abertas sem `accountId` não são mais tratadas como "admin" (que recebia chamadas
  de TODAS as contas): a conta é derivada do `clientId` no padrão `astrachat_accN`
  quando o parâmetro não vem. Fim de chamada tocando/contato criado na conta errada.
- **Fim de contato com LID como número.** Contatos 1:1 vindos de `@lid` não são
  mais criados com o LID cru no `phone_number`; quando o número real (PN) resolve
  depois, o telefone é preenchido (backfill) no contato existente — encontrado
  também pelo identifier `@lid` — em vez de duplicar.

### 🔐 Integração & segurança

- **Token de widget por conta.** `POST /api/widget-tokens` (com a chave-mestra)
  devolve um token efêmero, escopado a uma conta (e opcionalmente inbox), que abre
  só a superfície de widget (eventos/resolve/chamadas) e, no SSE, **só recebe
  eventos da própria conta** (senão `403 account_scope_mismatch`). Evita pôr a
  chave-mestra no navegador. `GET /api/widget-key` devolve a chave estática por
  instância, ou **409 explícito** quando não configurada.

### 🎙️ Mensagens & mídia

- **Nota de voz (PTT) com duração e waveform.** O envio de áudio aceita `seconds`
  e `waveform`; quando não vêm, o servidor estima a duração pela granule do
  OGG/Opus e gera um waveform aproximado. Antes a nota chegava sem tempo e com
  barra reta.
- **Download de mídia recebida** (`GET /api/sessions/{sid}/messages/{id}/media`,
  decifra imagem/áudio/vídeo/documento/sticker), **citação (`quotedMessageId`) e
  menções** no envio (texto/imagem/vídeo/áudio/documento), novo evento de webhook
  **`deleted`** quando o contato apaga uma mensagem para todos, `senderPhone`/
  `chatPhone` (telefone real do `@lid`) no webhook, e marcação de tipo de conversa
  (individual/grupo/canal/broadcast) em `/chats`.

### 🖥️ Painel

- Mostra o **número conectado** e o **último número** após desconectar (formato BR),
  e remove o sufixo de device (`:N`) do número na lista de conexões.

### 🛠️ Infra & dependências

- whatsmeow atualizado (28-08-2026); build do codec MLow via **submódulo**
  (não depende mais de clonar o GitHub em tempo de build); **logs de diagnóstico
  de SIP/mídia opt-in** via `WACALLS_SIP_DEBUG` (desligados por padrão).

## v0.0.7 — 2026-08-26

Reflexo de mensagens editadas no Chatwoot, captura da origem de anúncios (Click
to WhatsApp), transporte de áudio da chamada por WebSocket para integrações de
voz/IA, e melhorias de estabilidade de conexão.

### 💬 Chatwoot & Mensagens

- **Mensagem editada pelo contato agora aparece.** Quando o cliente edita uma
  mensagem no WhatsApp, o Chatwoot passa a mostrar um balão **"✏️ Editada:"** com
  o texto novo, ligado à mensagem original. Cobre inclusive a edição
  **criptografada** (`secretEncryptedMessage`), que antes chegava vazia. O webhook
  ganhou os campos `edited` e `editedId`.
- **Origem de anúncio (Click to WhatsApp).** Quando o contato chega por um anúncio
  do Facebook/Instagram, a primeira mensagem traz um objeto `referral` no webhook
  (click id `ctwaClid`, link, título, `ref`, source/medium) — o "UTM" do WhatsApp
  — e a origem é registrada como nota na conversa do Chatwoot.
- **Correção: documento chegando como `.bin` no Android.** PDFs e arquivos
  enviados pelo Chatwoot chegavam sem extensão/mimetype correto e o celular do
  cliente abria como `.bin`. Agora o tipo é resolvido pelo cabeçalho HTTP e pela
  assinatura do arquivo.

### 🔌 Estabilidade & Conexão

- **Fim do "Será desconectado hoje".** A conta era marcada como inativa e agendada
  para remoção mesmo com o bridge conectado 24/7. Agora enviamos presença
  `available` (com espera pelo pushname real e reforço periódico), mantendo o
  dispositivo ativo.
- **Atualização do whatsmeow.** Endereçamento LID em conversas diretas, correção
  de download de mídia e isolamento da fila de handlers por conexão (mais
  estabilidade geral da API) + dependências atualizadas.

### 🎙️ Áudio da chamada (integrações de voz/IA)

- **Transporte de áudio da chamada por WebSocket** — PCM16 full-duplex direto (sem
  Opus) com eventos opt-in (`?events=1`). Contrato estável para um agente de
  voz/IA consumir o áudio da ligação em tempo real.

### 🛠️ Infra & Diagnóstico

- **Revisão de build embutida na imagem** (`org.opencontainers.image.revision`) —
  identifica exatamente qual commit está rodando.
- Logs de diagnóstico do SSE e do broadcast de chamada recebida; revalidação de
  cache do `widget.js`.

## v0.0.6 — 2026-08-14

Correção de sincronização de chamada entre dispositivos, conexão de sessão por
código, transporte de áudio alternativo para redes restritivas e documentação da
API completa.

### 📞 Chamadas

- **Correção: outros dispositivos paravam de tocar.** Numa ligação para um número
  com vários aparelhos vinculados (celular + WhatsApp Web etc.), ao atender em um
  device os demais continuavam tocando — e recusar em um podia derrubar a chamada
  já ativa. Agora, no primeiro atendimento é enviado
  `terminate reason="accepted_elsewhere"` para os aparelhos que não atenderam,
  vale o **primeiro accept** e só o aparelho que atendeu pode encerrar.
- **Transporte de áudio por WebSocket** (opt-in) — alternativa ao WebRTC para
  redes/proxies que bloqueiam UDP (Cloudflare, firewall corporativo). O áudio
  trafega como PCM sobre WSS/443. Ativação manual (`?transport=ws`); o padrão
  segue sendo WebRTC. Modo WebSocket é áudio-only.

### 🔗 Conexão de conta

- **Conectar por código, além do QR.** Na tela de pareamento há um seletor
  **QR / Código**: informe o número e receba um código de 8 dígitos para digitar
  no WhatsApp (*Aparelhos conectados → Conectar com número de telefone*).

### 📖 API & Documentação

- **OpenAPI 100% sincronizado.** Documentadas as 26 rotas que faltavam — incluindo
  Pix, produto, sticker, pareamento por código, controle de chamada
  (espera/transferência/pickup), privacidade e mensagens temporárias.
  (`/api-docs.html`)

## v0.0.5 — 2026-08-10

Atualização grande: chamadas de vídeo, controles de chamada (espera e
transferência), entrega resiliente ao Chatwoot e vários novos envios.

### 📞 Chamadas de voz e vídeo

- **Chamada de vídeo (H264)** — envio e recebimento, no formato de extensão RTP
  atual do WhatsApp.
- **Sinalização de chamada corrigida** para o WhatsApp atual — antes a chamada
  não tocava no destino.
- **Upgrade/downgrade de vídeo no meio da chamada** (painel +
  `POST /api/sessions/{sid}/calls/{id}/video/{action}`).
- **Espera (hold/resume)** com música de espera e **atender em espera**.
- **Transferência cega** entre atendentes (troca de dono + ponte, sem tocar a
  perna do WhatsApp).
- **Toque fantasma** (fake call) — `POST /api/sessions/{sid}/calls/fake`.
- **Gravação:** flag `record` por chamada no start (além do opt-in da sessão) e
  correção do **áudio picotado** (mixagem por cursor de amostras, resync só em
  drift > 300 ms).
- Chamada recebida mostra **nome/telefone reais** (resolve LID → PN) em vez de
  `@lid`.
- Transporte: desliga mDNS e limita relays discados/abertos por chamada.

### 💬 Integração com o Chatwoot

- **Fila de reentrega durável:** mensagens recebidas não se perdem se o Chatwoot
  ficar indisponível — retry com backoff exponencial, persistente (sobrevive a
  restart do serviço) e idempotente por `source_id` (não duplica).
- **Legenda de documento na entrada:** PDF/arquivo com legenda chegava com o
  texto vazio → corrigido.
- **Documento como ".bin" no Android:** passa a usar mimetype e nome reais do
  anexo, com fallback por extensão.
- **Importa o histórico** de conversas para o Chatwoot ao conectar a conta.
- **Espelha mensagens enviadas pela API** (toggle `mirror_api`).
- Mensagens enviadas **pelo aparelho** entram como nota privada ("Enviado pelo
  aparelho").
- **Aviso de sessão desconectada** no Chatwoot (LoggedOut / StreamReplaced /
  TemporaryBan / ClientOutdated) via contato de sistema + webhook.
- **Chamada recebida escopada por conta** (multi-tenant) — não vaza para o widget
  de outra empresa.
- **Vídeo no widget do Chatwoot** (WebCodecs H264 sobre datachannel).

### 📤 Envios (API)

- **Documento com legenda:** o texto agora vai junto com o arquivo — no envio pelo
  Chatwoot e na API (novo campo `caption`), embrulhado em
  `documentWithCaptionMessage` (formato oficial do WhatsApp).
- **Figurinha** (sticker WebP).
- **Pix** (BR Code).
- **Produto** (imagem + legenda) e **produto nativo** (catálogo).
- Helper `flexFloat`: aceita numérico como string (compatibilidade com n8n).

### 🔒 Segurança

- **Chave de widget escopada** (`WACALLS_WIDGET_KEY`): o widget só acessa o
  necessário (`/api/events`, resolução de contato e endpoints de chamada); o
  painel segue com a chave mestre.

### 🖥️ Painel & Build

- Exibe o **ID da sessão** no cabeçalho, com botão de copiar.
- **Dockerfile arch-aware:** habilita o build **ARM64** do codec MLow.

## v0.0.4 — 2026-07-10

### 🐛 Correções

- **Codec de áudio portável (corrige crash em CPUs sem AVX):** o codec MLow
  (`libopus_mlow.so`) era compilado com `-mavx` fixo, sem detecção de CPU em
  tempo de execução. Em servidores cujo processador não tem **AVX** (VPS com CPU
  restrita, processadores mais antigos), o AstraCalls **quebrava (SIGILL/SIGSEGV)**
  ao iniciar uma chamada — a ligação não completava. Agora o codec é compilado em
  baseline (SSE2), rodando em qualquer x86-64. Os fontes do MLow são C puro, sem
  perda funcional.

### ✨ Novidades

- **`groups_skip_incoming`** na config do Chatwoot: com `groups: true`, não reflete
  as mensagens dos outros membros do grupo (quando outra fonte já as traz pro mesmo
  inbox), postando só as mensagens do próprio aparelho e os avisos de entrada/saída —
  evita duplicação.

## v0.0.3 — 2026-07-10

Melhorias na integração com o Chatwoot: paridade com a Evolution e cobertura de
grupos. Todas as flags novas ficam na mesma config `POST /api/sessions/{sid}/chatwoot`.

### ✨ Novidades

**Assinatura do atendente e paridade com a Evolution**
- `sign_msg` — prefixa `*Nome do atendente*` no texto e na legenda de mídia das
  mensagens de saída (o nome vem do sender do webhook; não fica salvo na conversa)
- `always_online` — mantém a presença da conta sempre como online
- `read_messages` — confirma leitura automática das mensagens recebidas

**Grupos no Chatwoot**
- Mensagens que a conta envia **pelo aparelho** dentro de um grupo agora refletem
  no Chatwoot como nota privada (antes só conversas 1:1 espelhavam)
- Eventos de participantes de grupo (entrar, sair, virar/deixar de ser admin) —
  os mesmos avisos que o WhatsApp mostra na janela do grupo:
  - Novo evento de webhook `group_participants` (`group`, `actor`, `joined`, `left`, `promoted`, `demoted`)
  - Nota informativa na conversa do grupo (➕ entrou / ➖ saiu / ⭐ admin)

## v0.0.2 — 2026-07-08

Primeira versão estável desde a v0.0.1. Destaques: API completa estilo WAHA,
recepção de novos tipos de mensagem no Chatwoot, recursos avançados do whatsmeow
e suporte a pareamento por passkey.

### ✨ Novidades

**API completa (compatível com clientes estilo WAHA)**
- Mensagens e contatos
- Grupos (criar, participantes, admin)
- Canais, status, presença e perfil
- Histórico de conversas e mensagens
- Aliases de compatibilidade nos payloads (`id`/`chatId`/`subject`/`role`/`from`…)
- Documentação OpenAPI/Swagger de todas as rotas

**Novos tipos de mensagem recebida (renderizados no Chatwoot e no webhook)**
- Enquete/poll — criação, encaminhamento e recebimento de votos decodificados
- Figurinha (sticker/WebP) vira anexo
- Catálogo/produto e pedido do WhatsApp Business
- Cobrança Pix
- Evento do WhatsApp (nome/descrição/data BRT/local/link) + RSVP (Vou/Talvez/Não vou)
- Contato/vCard (nome + telefones)
- Reação (com o ID da mensagem reagida)
- Visualização única (desembrulha ViewOnce V2/V2Extension/legado; avisa quando indisponível)

**Recursos avançados do whatsmeow**
- Pareamento por código (sem QR)
- Privacidade da conta (leitura e alteração; privacidade de status)
- Mensagens temporárias (padrão e por conversa)
- Admin de grupo — solicitações de entrada, modo de aprovação e quem pode adicionar membros
- Perfil Business de contato e link/QR "me adicione"

**Passkey (WebAuthn)**
- Pareamento de contas que o WhatsApp passou a exigir passkey
- Extensão AstraCalls Passkey (Chrome) + integração no painel e download pelo próprio painel

**Integração Chatwoot**
- Abre conversas de grupos e canais (com toggles)
- Espelha como nota privada as mensagens 1:1 enviadas pelo aparelho (anti-loop por id)
- Resposta com citação bidirecional (Chatwoot ↔ WhatsApp)
- Grava `source_id` na mensagem de saída do agente
- Não reutiliza contato de grupo legado em conversa 1:1

**Chamadas**
- Gravação de chamada opt-in por sessão → nota privada no Chatwoot + webhook
- Disparo em massa de ligações com áudio pré-gravado

**Rede**
- Proxy de saída por sessão (http/https/socks5) via painel e API

**Interface**
- Redesign com identidade AstraCalls (logo, favicon, paleta navy/azul, layout de cards flutuantes, pt-BR)

### 🐛 Ajustes
- Selects de áudio responsivos (empilham no mobile, não estouram o box)
- Cabeçalho da conta responsivo (ações quebram linha; rótulos viram ícone no mobile)
- Bolinha do Switch encosta corretamente no fim
- Sidebar e conteúdo unificados num único container

## v0.0.1 — 2026-06-26

Versão inicial marcada do AstraCalls (chamadas WhatsApp no navegador + integração Chatwoot).

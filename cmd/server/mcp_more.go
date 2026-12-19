package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Ferramentas MCP do restante da API (catálogo, produtos, canais, status,
// comunidades, perfil, privacidade, agendamento, campanhas, controle de
// chamadas etc.). São declaradas por tabela: o caminho tem {parâmetros} que
// saem dos argumentos; nos GET/DELETE os campos listados em query viram query
// string; nos POST/PUT os demais argumentos vão no corpo JSON como vieram (a
// rota valida). Ficam de fora só as rotas de mídia em tempo real (WebRTC/WS),
// de pareamento e de administração da conta (webhooks, Chatwoot, SIP, proxy,
// chaves MCP).

type mcpRoute struct {
	name, title, desc string
	method, path      string
	props             map[string]any
	required          []string
	query             []string // GET/DELETE: argumentos que vão na query
	destructive       bool
	pre               func(a mcpArgs) error // normaliza/valida os argumentos antes de montar a chamada
	post              func(v any) any       // ajusta a resposta
}

var mcpPathParam = regexp.MustCompile(`\{([a-zA-Z]+)\}`)

func (rt mcpRoute) tool() mcpTool {
	params := map[string]bool{}
	for _, m := range mcpPathParam.FindAllStringSubmatch(rt.path, -1) {
		params[m[1]] = true
	}
	props := rt.props
	if props == nil {
		props = map[string]any{}
	}
	required := rt.required
	for p := range params { // parâmetro de caminho é sempre obrigatório
		if _, ok := props[p]; !ok {
			props[p] = pStr("ID (" + p + ").")
		}
		found := false
		for _, r := range required {
			found = found || r == p
		}
		if !found {
			required = append(required, p)
		}
	}
	inQuery := map[string]bool{}
	for _, q := range rt.query {
		inQuery[q] = true
	}
	return mcpTool{
		Name: rt.name, Title: rt.title, Description: rt.desc,
		Props: props, Required: required,
		ReadOnly: rt.method == "GET", Destructive: rt.destructive, Post: rt.post,
		Build: func(a mcpArgs) (mcpCall, error) {
			if rt.pre != nil {
				if err := rt.pre(a); err != nil {
					return mcpCall{}, err
				}
			}
			for _, r := range required {
				if _, err := a.need(r); err != nil {
					if _, isList := a[r].([]any); !isList {
						if _, isObj := a[r].(map[string]any); !isObj {
							return mcpCall{}, err
						}
					}
				}
			}
			path := mcpPathParam.ReplaceAllStringFunc(rt.path, func(m string) string {
				return seg(a.str(m[1 : len(m)-1]))
			})
			call := mcpCall{Method: rt.method, Path: path}
			q := url.Values{}
			body := map[string]any{}
			for k, v := range a {
				if k == "session" || params[k] || v == nil {
					continue
				}
				if inQuery[k] || rt.method == "GET" || rt.method == "DELETE" {
					if inQuery[k] {
						if l := a.list(k); len(l) > 0 && k == "ids" {
							q.Set(k, strings.Join(l, ","))
						} else if s := a.str(k); s != "" {
							q.Set(k, s)
						}
					}
					continue
				}
				body[k] = v
			}
			if len(q) > 0 {
				call.Query = q
			}
			if rt.method == "POST" || rt.method == "PUT" {
				call.Body = body
			}
			return call, nil
		},
	}
}

var (
	argCallID      = pStr("ID da chamada (veja o evento/histórico ou start_call).")
	argChannelID   = pStr("ID do canal (newsletter, termina em @newsletter).")
	argCommunityID = pStr("ID da comunidade (termina em @g.us).")
	argProductID   = pStr("ID do produto no catálogo.")
	argCaption     = pStr("Legenda (opcional).")
	argEnabled     = pBool("true liga, false desliga.")
	argText        = pStr("Texto da mensagem.")
	argParticip    = pList("Telefones (DDI+DDD, só dígitos).")
	argButtonsCTA  = map[string]any{"type": "array", "description": "Botões: [{type: url|copy|call|reply, displayText, url?, copyCode?, phoneNumber?, id?}].", "items": map[string]any{"type": "object"}}
	argObjList     = func(desc string) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "object"}}
	}
)

func init() {
	for _, rt := range mcpMoreRoutes {
		mcpTools = append(mcpTools, rt.tool())
	}
}

func mp(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return m
}

var mcpMoreRoutes = []mcpRoute{
	// ----- mensagens: tipos novos (dez/2026) -----
	{name: "send_album", title: "Enviar álbum", method: "POST", path: "/messages/album",
		desc: "Envia 2 a 30 fotos/vídeos num bloco só (álbum). Cada item: url ou base64, caption opcional, type image|video (opcional).",
		props: mp("to", argTo, "items", map[string]any{"type": "array", "description": "Itens do álbum.", "items": map[string]any{
			"type": "object", "properties": map[string]any{"url": pStr("URL da mídia."), "base64": pStr("Mídia em base64."),
				"caption": pStr("Legenda."), "type": pStr("image ou video.")}}}),
		required: []string{"to", "items"}},
	{name: "request_phone_number", title: "Pedir número do contato", method: "POST", path: "/messages/request-phone",
		desc:  "Pede ao contato que compartilhe o telefone (útil quando ele só aparece como LID).",
		props: mp("to", argTo), required: []string{"to"}},
	{name: "request_location", title: "Pedir localização", method: "POST", path: "/messages/request-location",
		desc:  "Envia o botão \"Enviar localização\" para o contato. text opcional vai antes como mensagem comum.",
		props: mp("to", argTo, "text", pStr("Texto antes do pedido (opcional).")), required: []string{"to"}},
	{name: "send_view_once_text", title: "Enviar texto de visualização única", method: "POST", path: "/messages/view-once-text",
		desc:  "Texto que some depois de lido.",
		props: mp("to", argTo, "text", argText), required: []string{"to", "text"}},
	// ----- mensagens: outros tipos -----
	{name: "send_sticker", title: "Enviar figurinha", method: "POST", path: "/messages/sticker",
		desc:  "Envia uma figurinha (WebP, PNG ou JPG; é convertida). Informe url ou base64.",
		props: withMedia(mp("to", argTo, "animated", pBool("Figurinha animada."))), required: []string{"to"}},
	{name: "send_sound_sticker", title: "Enviar figurinha com som", method: "POST", path: "/messages/sound-sticker",
		desc: "Envia figurinha COM SOM (o som toca ao tocar nela). Só conversa individual. Sem imagem/áudio usa a figurinha de demonstração.",
		props: mp("to", argPhone, "stickerUrl", pStr("URL da imagem/GIF/vídeo da figurinha."), "stickerBase64", pStr("Imagem em base64."),
			"audioUrl", pStr("URL do áudio (até 15 s)."), "audioBase64", pStr("Áudio em base64."),
			"packName", pStr("Nome do pacote (opcional)."), "publisher", pStr("Autor (opcional)."), "emojis", pList("Emojis da figurinha (opcional).")),
		required: []string{"to"}},
	{name: "send_ptv", title: "Enviar nota de vídeo", method: "POST", path: "/messages/ptv",
		desc:  "Envia uma nota de vídeo (vídeo redondo, PTV). Informe url ou base64.",
		props: withMedia(mp("to", argTo, "quotedMessageId", argQuoted)), required: []string{"to"}},
	{name: "send_link_preview", title: "Enviar link com prévia", method: "POST", path: "/messages/link-preview",
		desc:     "Envia texto com prévia de um link: título, descrição e foto são lidos da página; os campos informados têm prioridade.",
		props:    mp("to", argTo, "url", pStr("Link (vazio = o primeiro link do texto)."), "text", pStr("Texto (opcional; o link é anexado se faltar)."), "title", pStr("Título da prévia (opcional)."), "description", pStr("Descrição da prévia (opcional)."), "image", pStr("URL da foto da prévia (opcional).")),
		required: []string{"to"}},
	{name: "send_disappearing_text", title: "Texto que some após lido", method: "POST", path: "/messages/disappearing",
		desc:     "Envia um texto que some depois de lido.",
		props:    mp("to", argTo, "text", argText, "afterReadSeconds", pNum("Segundos após a leitura (padrão do WhatsApp se omitido).")),
		required: []string{"to", "text"}},
	{name: "forward_message", title: "Encaminhar mensagem", method: "POST", path: "/messages/forward",
		desc:  "Encaminha uma mensagem existente do histórico para outro destino.",
		props: mp("to", argTo, "messageId", argMessageID), required: []string{"to", "messageId"}},
	{name: "send_event", title: "Enviar evento", method: "POST", path: "/messages/event",
		desc: "Cria/envia um EVENTO (convite com data, local e link).",
		props: mp("to", argTo, "name", pStr("Nome do evento."), "description", pStr("Descrição."), "startTime", pNum("Início (Unix, segundos)."),
			"endTime", pNum("Fim (Unix, segundos; opcional)."), "location", pStr("Local (opcional)."), "joinLink", pStr("Link da chamada (opcional)."), "isCanceled", pBool("Marca como cancelado.")),
		required: []string{"to", "name", "startTime"}},
	{name: "respond_event", title: "Responder evento", method: "POST", path: "/messages/event-response",
		desc:     "Responde (RSVP) um evento recebido.",
		props:    mp("to", argTo, "eventMessageId", argMessageID, "response", pEnum("Resposta.", "going", "not_going", "maybe")),
		required: []string{"eventMessageId", "response"}},
	{name: "vote_poll", title: "Votar em enquete", method: "POST", path: "/messages/poll-vote",
		desc:     "Vota numa enquete recebida.",
		props:    mp("to", argTo, "pollMessageId", argMessageID, "selectedNames", pList("Opções escolhidas (texto exato).")),
		required: []string{"pollMessageId", "selectedNames"}},
	{name: "send_cta_buttons", title: "Enviar botões de ação", method: "POST", path: "/messages/interactive",
		desc:     "Botões de ação (CTA): abrir URL, copiar código, ligar ou resposta rápida.",
		props:    mp("to", argTo, "body", pStr("Texto."), "footer", pStr("Rodapé (opcional)."), "buttons", argButtonsCTA),
		required: []string{"to", "buttons"}},
	{name: "send_carousel", title: "Enviar carrossel", method: "POST", path: "/messages/carousel",
		desc: "Carrossel de cards (imagem + título + texto + botões).",
		props: mp("to", argTo, "body", pStr("Texto acima do carrossel."),
			"cards", argObjList("Cards: [{imageUrl|base64, title, body, buttons:[{type,displayText,url?,id?,copyCode?,phoneNumber?}]}].")),
		required: []string{"to", "cards"}},
	{name: "send_form", title: "Enviar formulário (webview)", method: "POST", path: "/messages/form",
		desc: "Envia um botão que abre um formulário dentro do WhatsApp; as respostas chegam no webhook.",
		props: mp("to", argTo, "title", pStr("Título."), "body", pStr("Texto."), "footer", pStr("Rodapé."), "buttonText", pStr("Texto do botão."), "submitText", pStr("Texto do botão enviar."),
			"fields", argObjList("Campos: [{name, label, type: text|email|tel|number|textarea|select|date, options?, placeholder?, required?}].")),
		required: []string{"to", "fields"}},
	{name: "list_native_forms", title: "Formulários nativos", method: "GET", path: "/native-forms",
		desc: "Lista os formulários nativos criados no app WhatsApp Business."},
	{name: "send_native_form", title: "Enviar formulário nativo", method: "POST", path: "/messages/native-form",
		desc:     "Envia um formulário NATIVO do app WhatsApp Business (veja list_native_forms).",
		props:    mp("to", argTo, "flowId", pStr("ID do formulário."), "body", pStr("Texto."), "cta", pStr("Texto do botão.")),
		required: []string{"to", "flowId"}},
	{name: "send_pix", title: "Enviar cobrança Pix", method: "POST", path: "/messages/pix",
		desc: "Envia cobrança Pix (Copia e Cola / BR Code) com botão de copiar. Valores em {amount, currency} com amount em reais (250.00); só BRL.",
		props: mp("to", argTo, "key", pStr("Chave Pix."), "keyType", pStr("Tipo da chave: CPF, CNPJ, PHONE, EMAIL ou EVP (aleatória); opcional, é deduzido."),
			"amount", pPixMoney("Valor da cobrança."), "currency", argPixCurrency, "merchantName", pStr("Nome do recebedor."), "merchantCity", pStr("Cidade do recebedor."),
			"description", pStr("Descrição (opcional)."), "txid", pStr("Identificador (opcional)."), "code", pStr("BR Code pronto (alternativa à chave)."),
			"style", pStr("\"charge\" = cartão de cobrança nativo (WhatsApp Business); vazio = mensagem com botão copiar."), "footer", pStr("Rodapé."),
			"items", argMoneyItems),
		required: []string{"to"}, pre: mcpPixMoneyIn},
	{name: "send_product", title: "Enviar produto (imagem)", method: "POST", path: "/messages/product",
		desc: "Envia um produto como imagem + legenda formatada (preço, link). Funciona em qualquer conta.",
		props: mp("to", argTo, "title", pStr("Nome do produto."), "description", pStr("Descrição."), "price", pNum("Preço."), "salePrice", pNum("Preço promocional."),
			"currency", pStr("Moeda (padrão BRL)."), "url", pStr("Link do produto."), "imageUrl", pStr("URL da imagem."), "image", pStr("Imagem em base64."), "footer", pStr("Rodapé.")),
		required: []string{"to", "title"}},
	{name: "send_product_native", title: "Enviar produto do catálogo", method: "POST", path: "/messages/product-native",
		desc: "Envia um produto NATIVO do catálogo do WhatsApp Business (card com foto, nome, preço e botão Ver). Basta o productId: foto, título, descrição e preço vêm do catálogo da conta; os campos opcionais só sobrescrevem.",
		props: mp("to", argTo, "productId", argProductID, "businessJid", pStr("Dono do catálogo (opcional; padrão: esta conta)."), "title", pStr("Título (opcional)."),
			"description", pStr("Descrição (opcional)."), "price", pNum("Preço (opcional)."), "currency", pStr("Moeda."), "imageUrl", pStr("URL da imagem (opcional).")),
		required: []string{"to", "productId"}},
	{name: "send_catalog", title: "Enviar catálogo", method: "POST", path: "/messages/catalog",
		desc:     "Envia a mensagem de catálogo (abre a vitrine da conta Business).",
		props:    mp("to", argTo, "body", pStr("Texto."), "footer", pStr("Rodapé."), "productId", pStr("Produto de capa (opcional).")),
		required: []string{"to"}},
	{name: "new_message_id", title: "Gerar ID de mensagem", method: "GET", path: "/messages/new-message-id",
		desc: "Gera um ID de mensagem para envio idempotente."},

	// ----- catálogo (WhatsApp Business) -----
	{name: "list_catalog", title: "Listar catálogo", method: "GET", path: "/catalog",
		desc:  "Lista os produtos do catálogo da conta WhatsApp Business. price e salePrice vêm como {amount, currency}, com amount na unidade principal da moeda (250.00 = R$ 250,00); o valor bruto do WhatsApp (milésimos) fica em priceAmount1000.",
		props: mp("limit", argLimit, "cursor", pStr("Cursor da próxima página.")), query: []string{"limit", "cursor"}, post: mcpCatalogMoneyOut},
	{name: "get_product", title: "Ver produto", method: "GET", path: "/catalog/products/{id}",
		desc:  "Consulta um produto do catálogo e a situação da análise do WhatsApp. price e salePrice vêm como {amount, currency} (amount na unidade principal: 250.00 = R$ 250,00); o bruto em milésimos fica em priceAmount1000.",
		props: mp("id", argProductID, "by", pEnum("Buscar por id (padrão) ou retailerId.", "id", "retailerId")), query: []string{"by"}, post: mcpCatalogMoneyOut},
	{name: "create_product", title: "Cadastrar produto", method: "POST", path: "/catalog/products",
		desc: "Cadastra um produto no catálogo (passa pela análise do WhatsApp). Preços em {amount, currency}, amount na unidade principal (250.00 = R$ 250,00).",
		props: mp("name", pStr("Nome."), "description", pStr("Descrição."), "price", pMoney("Preço."), "salePrice", pMoney("Preço promocional (opcional, mesma moeda)."),
			"retailerId", pStr("Código do produto (SKU)."), "url", pStr("Link."), "isHidden", pBool("Cadastrar oculto."),
			"imageUrls", pList("URLs das imagens."), "images", pList("Imagens em base64."), "originCountryCode", pStr("País de origem (ex.: BR).")),
		required: []string{"name", "price"}, pre: mcpProductMoneyIn, post: mcpCatalogMoneyOut},
	{name: "update_product", title: "Editar produto", method: "PUT", path: "/catalog/products/{id}",
		desc: "Edita um produto do catálogo (experimental). Preços em {amount, currency}, amount na unidade principal (250.00 = R$ 250,00).",
		props: mp("id", argProductID, "name", pStr("Nome."), "description", pStr("Descrição."), "price", pMoney("Preço."), "salePrice", pMoney("Preço promocional (mesma moeda)."),
			"retailerId", pStr("Código (SKU)."), "url", pStr("Link."), "isHidden", pBool("Oculto."), "imageUrls", pList("URLs das imagens.")),
		pre: mcpProductMoneyIn, post: mcpCatalogMoneyOut},
	{name: "set_product_visibility", title: "Ocultar/mostrar produto", method: "PUT", path: "/catalog/products/{id}/visibility",
		desc:  "Oculta ou mostra um produto do catálogo (experimental).",
		props: mp("id", argProductID, "hidden", pBool("true oculta, false mostra.")), required: []string{"hidden"}},
	{name: "delete_product", title: "Apagar produto", method: "DELETE", path: "/catalog/products/{id}", destructive: true,
		desc:  "Apaga produto(s) do catálogo (experimental). Use ids para apagar vários.",
		props: mp("id", argProductID, "ids", pList("Outros IDs para apagar junto (opcional).")), query: []string{"ids"}},
	{name: "set_catalog_cart", title: "Carrinho do catálogo", method: "PUT", path: "/catalog/settings",
		desc:  "Liga ou desliga o carrinho de compras do catálogo.",
		props: mp("cartEnabled", pBool("true liga o carrinho.")), required: []string{"cartEnabled"}},
	{name: "list_collections", title: "Listar coleções", method: "GET", path: "/catalog/collections",
		desc: "Lista as coleções do catálogo."},
	{name: "create_collection", title: "Criar coleção", method: "POST", path: "/catalog/collections",
		desc:  "Cria uma coleção no catálogo.",
		props: mp("name", pStr("Nome."), "productIds", pList("Produtos da coleção.")), required: []string{"name"}},
	{name: "update_collection", title: "Editar coleção", method: "PUT", path: "/catalog/collections/{id}",
		desc:  "Adiciona ou tira produtos da coleção (renomear é experimental).",
		props: mp("id", pStr("ID da coleção."), "name", pStr("Novo nome."), "addProductIds", pList("Produtos a incluir."), "removeProductIds", pList("Produtos a tirar."))},
	{name: "delete_collection", title: "Apagar coleção", method: "DELETE", path: "/catalog/collections/{id}", destructive: true,
		desc:  "Apaga coleção(ões) do catálogo.",
		props: mp("id", pStr("ID da coleção."), "ids", pList("Outros IDs (opcional).")), query: []string{"ids"}},
	{name: "charge_order", title: "Cobrar pedido", method: "POST", path: "/orders/{orderId}/charge",
		desc: "Aceita um pedido recebido mandando a cobrança Pix (como \"Aceitar pedido\" do app). Preço unitário de cada item em {amount, currency}, amount em reais (250.00); só BRL.",
		props: mp("orderId", pStr("ID do pedido (do webhook)."), "to", argPhone, "items", argMoneyItems, "currency", argPixCurrency,
			"key", pStr("Chave Pix."), "keyType", pStr("Tipo da chave."), "merchantName", pStr("Recebedor."), "reference", pStr("Referência."), "body", pStr("Texto."), "footer", pStr("Rodapé.")),
		required: []string{"to", "items"}, pre: mcpPixMoneyIn},

	// ----- status / stories -----
	{name: "post_status_text", title: "Postar status de texto", method: "POST", path: "/status/text",
		desc: "Posta um status (story) de texto.", props: mp("text", argText), required: []string{"text"}},
	{name: "post_status_image", title: "Postar status de imagem", method: "POST", path: "/status/image",
		desc: "Posta um status (story) de imagem. Informe url ou base64.", props: withMedia(mp("caption", argCaption))},
	{name: "post_status_video", title: "Postar status de vídeo", method: "POST", path: "/status/video",
		desc: "Posta um status (story) de vídeo. Informe url ou base64.", props: withMedia(mp("caption", argCaption))},
	{name: "post_status_audio", title: "Postar status de áudio", method: "POST", path: "/status/audio",
		desc: "Posta um status (story) de áudio. Informe url ou base64.", props: withMedia(mp())},
	{name: "post_group_status", title: "Postar status do grupo", method: "POST", path: "/groups/{groupId}/status",
		desc:  "Posta um status do grupo (24 h): texto ou imagem.",
		props: mp("groupId", argGroupID, "text", pStr("Texto."), "backgroundColor", pStr("Cor de fundo (#RRGGBB)."), "imageUrl", pStr("URL da imagem."), "base64", argBase64, "caption", argCaption)},

	// ----- canais -----
	{name: "list_channels", title: "Listar canais", method: "GET", path: "/channels", desc: "Lista os canais que a conta segue."},
	{name: "get_channel", title: "Ver canal", method: "GET", path: "/channels/{id}", desc: "Info de um canal.", props: mp("id", argChannelID)},
	{name: "get_channel_messages", title: "Mensagens do canal", method: "GET", path: "/channels/{id}/messages",
		desc: "Mensagens recentes de um canal.", props: mp("id", argChannelID, "limit", argLimit), query: []string{"limit"}},
	{name: "follow_channel", title: "Seguir canal", method: "POST", path: "/channels/{id}/follow", desc: "Segue um canal.", props: mp("id", argChannelID)},
	{name: "unfollow_channel", title: "Deixar de seguir canal", method: "POST", path: "/channels/{id}/unfollow", desc: "Deixa de seguir um canal.", props: mp("id", argChannelID)},
	{name: "mute_channel", title: "Silenciar canal", method: "POST", path: "/channels/{id}/mute", desc: "Silencia um canal.", props: mp("id", argChannelID)},
	{name: "unmute_channel", title: "Reativar canal", method: "POST", path: "/channels/{id}/unmute", desc: "Tira o silêncio de um canal.", props: mp("id", argChannelID)},

	// ----- comunidades -----
	{name: "create_community", title: "Criar comunidade", method: "POST", path: "/communities",
		desc:  "Cria uma comunidade (com grupo de avisos).",
		props: mp("name", pStr("Nome."), "description", pStr("Descrição."), "participants", argParticip), required: []string{"name"}},
	{name: "get_community", title: "Ver comunidade", method: "GET", path: "/communities/{communityId}",
		desc: "Dados da comunidade e grupos vinculados.", props: mp("communityId", argCommunityID)},
	{name: "list_community_groups", title: "Grupos da comunidade", method: "GET", path: "/communities/{communityId}/groups",
		desc: "Lista os grupos vinculados à comunidade.", props: mp("communityId", argCommunityID)},
	{name: "create_community_group", title: "Criar grupo na comunidade", method: "POST", path: "/communities/{communityId}/groups",
		desc:  "Cria um grupo novo já dentro da comunidade.",
		props: mp("communityId", argCommunityID, "name", pStr("Nome do grupo."), "participants", argParticip), required: []string{"name"}},
	{name: "link_community_groups", title: "Vincular grupos", method: "POST", path: "/communities/{communityId}/groups/link",
		desc: "Vincula grupos existentes à comunidade.", props: mp("communityId", argCommunityID, "groups", pList("IDs dos grupos (@g.us).")), required: []string{"groups"}},
	{name: "unlink_community_groups", title: "Desvincular grupos", method: "POST", path: "/communities/{communityId}/groups/unlink",
		desc: "Desvincula grupos da comunidade.", props: mp("communityId", argCommunityID, "groups", pList("IDs dos grupos (@g.us).")), required: []string{"groups"}},
	{name: "list_community_participants", title: "Membros da comunidade", method: "GET", path: "/communities/{communityId}/participants",
		desc: "Lista os membros da comunidade.", props: mp("communityId", argCommunityID)},
	{name: "add_community_participants", title: "Adicionar à comunidade", method: "POST", path: "/communities/{communityId}/participants/add",
		desc: "Adiciona pessoas à comunidade (pelo grupo de avisos).", props: mp("communityId", argCommunityID, "participants", argParticip), required: []string{"participants"}},

	// ----- grupos: administração -----
	{name: "get_group_join_info", title: "Info do convite", method: "GET", path: "/groups/join-info",
		desc: "Mostra o grupo de um link/código de convite antes de entrar.", props: mp("code", pStr("Código ou link do convite.")), required: []string{"code"}, query: []string{"code"}},
	{name: "revoke_group_invite", title: "Revogar convite", method: "POST", path: "/groups/{groupId}/invite/revoke", destructive: true,
		desc: "Revoga o link de convite atual e gera um novo.", props: mp("groupId", argGroupID)},
	{name: "set_group_picture", title: "Foto do grupo", method: "PUT", path: "/groups/{groupId}/picture",
		desc: "Define a foto do grupo (url ou base64).", props: mp("groupId", argGroupID, "url", argURL, "base64", argBase64)},
	{name: "set_group_announce", title: "Só admins enviam", method: "PUT", path: "/groups/{groupId}/settings/announce",
		desc: "Liga/desliga o modo em que só admins enviam mensagens.", props: mp("groupId", argGroupID, "enabled", argEnabled), required: []string{"enabled"}},
	{name: "set_group_locked", title: "Só admins editam", method: "PUT", path: "/groups/{groupId}/settings/locked",
		desc: "Liga/desliga o modo em que só admins editam as infos do grupo.", props: mp("groupId", argGroupID, "enabled", argEnabled), required: []string{"enabled"}},
	{name: "set_group_approval", title: "Aprovação de membros", method: "PUT", path: "/groups/{groupId}/settings/approval",
		desc: "Liga/desliga a aprovação de novos membros.", props: mp("groupId", argGroupID, "enabled", argEnabled), required: []string{"enabled"}},
	{name: "set_group_add_mode", title: "Quem adiciona membros", method: "PUT", path: "/groups/{groupId}/settings/add-mode",
		desc: "Define quem pode adicionar membros.", props: mp("groupId", argGroupID, "mode", pEnum("Quem adiciona.", "admin_add", "all_member_add")), required: []string{"mode"}},
	{name: "list_group_requests", title: "Pedidos de entrada", method: "GET", path: "/groups/{groupId}/requests",
		desc: "Lista os pedidos de entrada pendentes.", props: mp("groupId", argGroupID)},
	{name: "approve_group_requests", title: "Aprovar pedidos", method: "POST", path: "/groups/{groupId}/requests/approve",
		desc: "Aprova pedidos de entrada.", props: mp("groupId", argGroupID, "participants", argParticip), required: []string{"participants"}},
	{name: "reject_group_requests", title: "Rejeitar pedidos", method: "POST", path: "/groups/{groupId}/requests/reject",
		desc: "Rejeita pedidos de entrada.", props: mp("groupId", argGroupID, "participants", argParticip), required: []string{"participants"}},
	{name: "share_group_history", title: "Compartilhar histórico", method: "POST", path: "/groups/{groupId}/history/share",
		desc:  "Compartilha o histórico recente do grupo com participantes (depende de liberação do WhatsApp na conta).",
		props: mp("groupId", argGroupID, "participants", argParticip, "count", pNum("Quantas mensagens (opcional)."))},

	// ----- contatos / perfil / privacidade -----
	{name: "get_business_profile", title: "Perfil comercial", method: "GET", path: "/contacts/{phone}/business",
		desc: "Perfil comercial (Business) de um contato: endereço, e-mail, site, categoria.", props: mp("phone", argPhone)},
	{name: "list_blocked", title: "Contatos bloqueados", method: "GET", path: "/blocklist", desc: "Lista os contatos bloqueados."},
	{name: "subscribe_presence", title: "Acompanhar presença", method: "POST", path: "/presence/{phone}/subscribe",
		desc: "Passa a receber (no webhook) online/digitando de um contato.", props: mp("phone", argPhone)},
	{name: "set_presence", title: "Online/offline", method: "POST", path: "/presence",
		desc: "Define a presença global da conta (online ou offline).", props: mp("available", pBool("true = online.")), required: []string{"available"}},
	{name: "get_profile", title: "Meu perfil", method: "GET", path: "/profile", desc: "Dados da conta conectada (nome, recado, foto)."},
	{name: "set_profile_status", title: "Mudar recado", method: "PUT", path: "/profile/status",
		desc: "Define o recado (About) do próprio perfil.", props: mp("status", pStr("Novo recado.")), required: []string{"status"}},
	{name: "get_profile_qr", title: "Meu QR de contato", method: "GET", path: "/profile/qr",
		desc: "Link/QR do próprio contato.", props: mp("revoke", pBool("Gera um link novo (revoga o atual).")), query: []string{"revoke"}},
	{name: "get_privacy", title: "Privacidade", method: "GET", path: "/privacy", desc: "Configurações de privacidade da conta."},
	{name: "set_privacy", title: "Alterar privacidade", method: "PUT", path: "/privacy",
		desc: "Altera uma configuração de privacidade.",
		props: mp("name", pEnum("Item.", "groupadd", "last", "status", "profile", "readreceipts", "online", "calladd"),
			"value", pEnum("Quem.", "all", "contacts", "contact_blacklist", "match_last_seen", "known", "none")),
		required: []string{"name", "value"}},
	{name: "get_status_privacy", title: "Quem vê meus status", method: "GET", path: "/privacy/status", desc: "Quem pode ver os status (stories) da conta."},
	{name: "set_default_disappearing", title: "Temporárias padrão", method: "PUT", path: "/disappearing",
		desc:  "Mensagens temporárias padrão para novas conversas (0 desliga; 86400, 604800 ou 7776000).",
		props: mp("seconds", pNum("Duração em segundos.")), required: []string{"seconds"}},
	{name: "set_chat_disappearing", title: "Temporárias da conversa", method: "PUT", path: "/chats/{chatId}/disappearing",
		desc:  "Mensagens temporárias de uma conversa (0 desliga; 86400, 604800 ou 7776000).",
		props: mp("chatId", argTo, "seconds", pNum("Duração em segundos.")), required: []string{"seconds"}},
	{name: "get_options", title: "Opções da conta", method: "GET", path: "/options", desc: "Opções da conta (ler automático, sempre online etc.)."},
	{name: "set_options", title: "Alterar opções", method: "PUT", path: "/options",
		desc: "Altera opções da conta.", props: mp("read_messages", pBool("Marcar recebidas como lidas."), "always_online", pBool("Ficar sempre online."))},
	{name: "get_ab_props", title: "Flags da conta", method: "GET", path: "/abprops",
		desc: "Flags de experimento que o WhatsApp liberou para a conta.", props: mp("code", pStr("Filtrar por código (opcional).")), query: []string{"code"}},

	// ----- agendamento e campanhas -----
	{name: "schedule_message", title: "Agendar mensagem", method: "POST", path: "/schedule",
		desc:     "Agenda uma mensagem (texto ou imagem) para o futuro.",
		props:    mp("to", argTo, "sendAt", pNum("Quando enviar (Unix, segundos)."), "text", argText, "imageUrl", pStr("URL da imagem (opcional)."), "caption", argCaption),
		required: []string{"to", "sendAt"}},
	{name: "list_scheduled", title: "Agendamentos", method: "GET", path: "/schedule", desc: "Lista as mensagens agendadas."},
	{name: "cancel_scheduled", title: "Cancelar agendamento", method: "DELETE", path: "/schedule/{id}", destructive: true,
		desc: "Cancela um agendamento pendente.", props: mp("id", pStr("ID do agendamento."))},
	{name: "send_blast", title: "Disparar campanha", method: "POST", path: "/blast",
		desc: "Dispara uma campanha de mensagens (texto ou imagem) com intervalo anti-banimento. Use com moderação.",
		props: mp("to", pList("Telefones de destino."), "text", argText, "imageUrl", pStr("URL da imagem (opcional)."), "caption", argCaption,
			"delayMs", pNum("Intervalo entre envios em ms."), "jitterMs", pNum("Variação aleatória em ms.")),
		required: []string{"to"}},
	{name: "list_blasts", title: "Campanhas", method: "GET", path: "/blasts", desc: "Lista as campanhas da sessão."},
	{name: "get_blast", title: "Status da campanha", method: "GET", path: "/blasts/{id}", desc: "Status e resultado por destinatário de uma campanha.", props: mp("id", pStr("ID da campanha."))},
	{name: "cancel_blast", title: "Cancelar campanha", method: "POST", path: "/blasts/{id}/cancel", destructive: true,
		desc: "Cancela uma campanha em andamento.", props: mp("id", pStr("ID da campanha."))},

	// ----- chamadas: controle -----
	{name: "active_calls", title: "Chamadas ativas", method: "GET", path: "/calls", desc: "Quantas chamadas ativas a sessão tem (e o limite)."},
	{name: "accept_call", title: "Atender chamada", method: "POST", path: "/calls/{id}/accept", desc: "Atende uma chamada recebida.", props: mp("id", argCallID)},
	{name: "reject_call", title: "Rejeitar chamada", method: "POST", path: "/calls/{id}/reject", desc: "Rejeita uma chamada recebida.", props: mp("id", argCallID)},
	{name: "hold_call", title: "Pôr em espera", method: "POST", path: "/calls/{id}/hold",
		desc: "Coloca a chamada em espera, com música.", props: mp("id", argCallID, "moh", pBool("Tocar música (padrão true)."), "moh_url", pStr("URL de música própria (opcional)."))},
	{name: "resume_call", title: "Tirar da espera", method: "POST", path: "/calls/{id}/resume", desc: "Tira a chamada da espera.", props: mp("id", argCallID)},
	{name: "mute_call", title: "Mudo", method: "POST", path: "/calls/{id}/mute", desc: "Anuncia ao interlocutor que o microfone está mudo ou não.", props: mp("id", argCallID, "muted", pBool("true = mudo.")), required: []string{"muted"}},
	{name: "silence_call", title: "Silenciar toque", method: "POST", path: "/calls/{id}/silence", desc: "Silencia o toque da chamada recebida só na tela.", props: mp("id", argCallID, "silenced", pBool("true silencia."))},
	{name: "get_call_volume", title: "Volume da chamada", method: "GET", path: "/calls/{id}/volume", desc: "Volume atual da chamada.", props: mp("id", argCallID)},
	{name: "set_call_volume", title: "Ajustar volume", method: "POST", path: "/calls/{id}/volume", desc: "Ajusta o volume do interlocutor (percent 0–300; 100 = normal).", props: mp("id", argCallID, "percent", pNum("Volume em %."))},
	{name: "call_video", title: "Vídeo na chamada", method: "POST", path: "/calls/{id}/video/{action}",
		desc: "Pede, aceita, recusa ou para o vídeo numa chamada ativa.", props: mp("id", argCallID, "action", pEnum("Ação.", "request", "accept", "reject", "stop"))},
	{name: "transfer_call", title: "Transferir chamada", method: "POST", path: "/calls/{id}/transfer",
		desc: "Transferência para outro atendente (direta, fila ou todos). Veja list_call_agents.",
		props: mp("id", argCallID, "to", pStr("clientId do atendente (vazio = fila/todos)."), "mode", pEnum("Modo.", "direct", "queue", "all"),
			"ringSeconds", pNum("Segundos tocando por atendente (fila)."), "fromLabel", pStr("Nome de quem transfere."), "moh_url", pStr("Música de espera (opcional)."))},
	{name: "pickup_call", title: "Assumir chamada", method: "POST", path: "/calls/{id}/pickup", desc: "Assume uma chamada transferida.", props: mp("id", argCallID)},
	{name: "decline_transfer", title: "Recusar transferência", method: "POST", path: "/calls/{id}/transfer/decline", desc: "Recusa a oferta da fila (passa para o próximo).", props: mp("id", argCallID)},
	{name: "call_queue", title: "Fila de chamadas", method: "GET", path: "/calls/queue", desc: "Chamadas aguardando atendente (fila e transferências)."},
	{name: "list_call_agents", title: "Atendentes conectados", method: "GET", path: "/calls/agents",
		desc: "Atendentes conectados (para transferir/consultar).", props: mp("includeSelf", pBool("Incluir este cliente.")), query: []string{"includeSelf"}},
	{name: "consult_call", title: "Consultar colega", method: "POST", path: "/calls/{id}/consult",
		desc:  "Inicia transferência com consulta: cliente em espera enquanto fala com o colega.",
		props: mp("id", argCallID, "to", pStr("clientId do colega."), "fromLabel", pStr("Seu nome."), "moh_url", pStr("Música de espera (opcional).")), required: []string{"to"}},
	{name: "get_consult", title: "Estado da consulta", method: "GET", path: "/calls/{id}/consult", desc: "Estado da consulta em andamento.", props: mp("id", argCallID)},
	{name: "complete_consult", title: "Concluir consulta", method: "POST", path: "/calls/{id}/consult/complete", desc: "Conclui a consulta: o colega assume o cliente.", props: mp("id", argCallID)},
	{name: "cancel_consult", title: "Cancelar consulta", method: "POST", path: "/calls/{id}/consult/cancel", desc: "Cancela a consulta (cliente volta para você).", props: mp("id", argCallID, "reason", pStr("Motivo (opcional)."))},
	{name: "list_call_spies", title: "Quem espia", method: "GET", path: "/calls/{id}/spy", desc: "Lista quem está espiando a chamada.", props: mp("id", argCallID)},
	{name: "stop_call_spy", title: "Parar espionagem", method: "DELETE", path: "/calls/{id}/spy/{spyId}", destructive: true, desc: "Encerra um espião da chamada.", props: mp("id", argCallID, "spyId", pStr("ID do espião."))},
	{name: "get_moh", title: "Música de espera", method: "GET", path: "/moh", desc: "Música de espera da sessão."},
	{name: "set_moh", title: "Definir música de espera", method: "PUT", path: "/moh", desc: "Define a música de espera da sessão (url vazia volta à padrão).", props: mp("url", pStr("URL do áudio."))},
	{name: "start_group_call", title: "Chamada em grupo", method: "POST", path: "/calls/group",
		desc: "[Experimental] Inicia uma chamada em grupo.", props: mp("numbers", pList("Telefones."), "groupJid", argGroupID, "video", pBool("Com vídeo."))},
	{name: "end_group_call", title: "Encerrar chamada em grupo", method: "POST", path: "/calls/group/end", desc: "[Experimental] Encerra a chamada em grupo ativa."},
	{name: "group_call_roster", title: "Participantes da chamada em grupo", method: "GET", path: "/calls/group/roster", desc: "[Experimental] Quem está na chamada em grupo."},

	// ----- Meta AI -----
	{name: "ask_meta_ai", title: "Perguntar à Meta AI", method: "POST", path: "/meta-ai",
		desc:  "Pergunta à Meta AI pela conta conectada e devolve a resposta.",
		props: mp("prompt", pStr("Pergunta."), "imageUrl", pStr("Imagem (opcional)."), "timeoutSeconds", pNum("Tempo máximo de espera.")), required: []string{"prompt"}},
}

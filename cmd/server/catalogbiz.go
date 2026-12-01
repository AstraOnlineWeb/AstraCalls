package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	waBinary "go.mau.fi/whatsmeow/binary"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/socket"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Catálogo do WhatsApp Business pelo fluxo do DONO (o mesmo do WhatsApp Web):
//
//  1. IQ fb:thrift_iq smax_id=118 → o servidor manda uma <notification type="business">
//     com <wa_ad_account_nonce>;
//  2. IQ fb:thrift_iq smax_id=104 com <parameters><code>NONCE</code></parameters>
//     → <access_token>;
//  3. POST https://graph.facebook.com/graphql {access_token, doc_id, variables, locale}.
//
// doc_ids das mutations do WA Web (WAWebBizCatalogManagement*), extraídos pela lib
// Cobalt (Auties00/Cobalt, tools/web/graphql-extractor). O IQ antigo w:biz:catalog
// (Baileys) não tem mais resposta do servidor desde ~jul/2026.
const (
	bizGraphURL        = "https://graph.facebook.com/graphql"
	bizDocAddProduct   = "24249359867999500"
	bizDocEditProduct  = "9889773371084956"
	bizDocDeleteProd   = "9376108569185474"
	bizDocFetchCatalog = "9957894520961099"
	bizNonceWait       = 20 * time.Second
	bizTokenTTL        = 30 * time.Minute
)

// ---- captura do nonce ----
// O whatsmeow não trata notification type="business": só loga o nó recebido no
// logger "Recv" (Debugf("%s", *Node)). Este logger embrulha o do whatsmeow e
// entrega o nonce a quem estiver esperando. Só um pedido de token por vez (bizMu).

var (
	bizMu      sync.Mutex
	bizNonceCh = make(chan string, 1)
)

type nonceTapLogger struct {
	base waLog.Logger
	recv bool
}

func newNonceTapLogger(base waLog.Logger) waLog.Logger { return nonceTapLogger{base: base} }

func (l nonceTapLogger) Debugf(msg string, args ...any) {
	if l.recv && len(args) == 1 {
		if n, ok := args[0].(*waBinary.Node); ok && n.Tag == "notification" {
			if c, ok := n.GetOptionalChildByTag("wa_ad_account_nonce"); ok {
				if v := nodeContentString(c); v != "" {
					select {
					case bizNonceCh <- v:
					default:
					}
				}
			}
		}
	}
	l.base.Debugf(msg, args...)
}
func (l nonceTapLogger) Infof(msg string, args ...any)  { l.base.Infof(msg, args...) }
func (l nonceTapLogger) Warnf(msg string, args ...any)  { l.base.Warnf(msg, args...) }
func (l nonceTapLogger) Errorf(msg string, args ...any) { l.base.Errorf(msg, args...) }
func (l nonceTapLogger) Sub(module string) waLog.Logger {
	return nonceTapLogger{base: l.base.Sub(module), recv: module == "Recv"}
}

func nodeContentString(n waBinary.Node) string {
	switch v := n.Content.(type) {
	case []byte:
		return strings.TrimSpace(string(v))
	case string:
		return strings.TrimSpace(v)
	}
	return ""
}

// ---- token do dono ----

type bizToken struct {
	token string
	exp   time.Time
}

var bizTokens sync.Map // sessão id → bizToken

func (s *Session) bizAccessToken(ctx context.Context, force bool) (string, error) {
	if !force {
		if v, ok := bizTokens.Load(s.id); ok {
			if t := v.(bizToken); time.Now().Before(t.exp) {
				return t.token, nil
			}
		}
	}
	bizMu.Lock()
	defer bizMu.Unlock()
	select { // descarta nonce velho
	case <-bizNonceCh:
	default:
	}
	in := s.client.DangerousInternals()
	resp, err := in.SendIQ(ctx, whatsmeow.DangerousInfoQuery{
		Namespace: "fb:thrift_iq", Type: "get", To: types.ServerJID, SMaxID: "118",
	})
	if err != nil {
		return "", fmt.Errorf("pedido de nonce: %w", err)
	}
	if r, ok := resp.GetOptionalChildByTag("result"); ok {
		if st := r.AttrGetter().OptionalString("status"); st != "" && st != "Success" {
			return "", fmt.Errorf("WhatsApp respondeu %s ao pedir acesso ao catálogo (conta Business?)", st)
		}
	}
	var nonce string
	select {
	case nonce = <-bizNonceCh:
	case <-time.After(bizNonceWait):
		return "", errors.New("o WhatsApp não mandou o código de acesso do catálogo (a conta é WhatsApp Business?)")
	case <-ctx.Done():
		return "", ctx.Err()
	}
	resp, err = in.SendIQ(ctx, whatsmeow.DangerousInfoQuery{
		Namespace: "fb:thrift_iq", Type: "get", To: types.ServerJID, SMaxID: "104",
		Content: []waBinary.Node{{Tag: "parameters", Content: []waBinary.Node{{Tag: "code", Content: []byte(nonce)}}}},
	})
	if err != nil {
		return "", fmt.Errorf("troca do nonce: %w", err)
	}
	at, ok := resp.GetOptionalChildByTag("access_token")
	if !ok {
		// às vezes vem dentro de <result>
		if r, ok2 := resp.GetOptionalChildByTag("result"); ok2 {
			at, ok = r.GetOptionalChildByTag("access_token")
		}
	}
	tok := ""
	if ok {
		tok = nodeContentString(at)
	}
	if tok == "" {
		return "", errors.New("o WhatsApp não devolveu o token do catálogo")
	}
	bizTokens.Store(s.id, bizToken{token: tok, exp: time.Now().Add(bizTokenTTL)})
	s.log.Info("token do catálogo obtido")
	return tok, nil
}

// bizGraphQL chama o GraphQL do dono; renova o token uma vez se ele expirou.
func (s *Session) bizGraphQL(ctx context.Context, docID string, variables any) (map[string]json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := s.bizAccessToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(map[string]any{
			"access_token": tok, "doc_id": docID, "variables": variables, "locale": "pt_BR",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, bizGraphURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Origin", socket.Origin)
		resp, err := (&http.Client{Timeout: 40 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		var out struct {
			Data   map[string]json.RawMessage `json:"data"`
			Errors []struct {
				Message     string `json:"message"`
				Summary     string `json:"summary"`
				Description string `json:"description"`
				Code        int    `json:"code"`
			} `json:"errors"`
			Error *struct {
				Message string `json:"message"`
				Code    int    `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("resposta inválida do catálogo (HTTP %d): %.200s", resp.StatusCode, raw)
		}
		if out.Error != nil {
			if attempt == 0 && (out.Error.Code == 190 || resp.StatusCode == 401) {
				continue // token expirado → renova
			}
			return nil, fmt.Errorf("catálogo: %s (code %d)", out.Error.Message, out.Error.Code)
		}
		if len(out.Errors) > 0 {
			e := out.Errors[0]
			msg := e.Description
			if msg == "" {
				msg = e.Summary
			}
			if msg == "" {
				msg = e.Message
			}
			return out.Data, fmt.Errorf("catálogo: %s (code %d)", msg, e.Code)
		}
		return out.Data, nil
	}
	return nil, errors.New("catálogo: token recusado")
}

// ---- foto do produto ----

// uploadProductImage sobe a foto SEM criptografia em /product/image (como o
// WhatsApp Web faz para catálogo) e devolve a URL mmg.whatsapp.net.
func (s *Session) uploadProductImage(ctx context.Context, data []byte) (string, error) {
	sum := sha256.Sum256(data)
	mc, err := s.client.DangerousInternals().RefreshMediaConn(ctx, false)
	if err != nil {
		return "", fmt.Errorf("media conn: %w", err)
	}
	if len(mc.Hosts) == 0 {
		return "", errors.New("media conn sem hosts")
	}
	token := base64.URLEncoding.EncodeToString(sum[:])
	u := url.URL{
		Scheme:   "https",
		Host:     mc.Hosts[0].Hostname,
		Path:     "/product/image/" + token,
		RawQuery: url.Values{"auth": {mc.Auth}, "token": {token}}.Encode(),
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Origin", socket.Origin)
	req.Header.Set("Referer", socket.Origin+"/")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upload da foto do produto: status %d", resp.StatusCode)
	}
	var out struct {
		URL        string `json:"url"`
		DirectPath string `json:"direct_path"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("resposta do upload: %w", err)
	}
	if out.DirectPath != "" {
		return "https://mmg.whatsapp.net" + out.DirectPath, nil
	}
	if out.URL != "" {
		return out.URL, nil
	}
	return "", errors.New("upload da foto sem direct_path")
}

// ---- produto ----

type bizProductInput struct {
	Name        *string  `json:"name"`
	Description *string  `json:"description"`
	Price       *float64 `json:"price"`     // em reais (199.90)
	SalePrice   *float64 `json:"salePrice"` // promoção, opcional
	Currency    *string  `json:"currency"`
	RetailerID  *string  `json:"retailerId"`
	URL         *string  `json:"url"`
	IsHidden    *bool    `json:"isHidden"`
	Images      []string `json:"images"`    // base64
	ImageURLs   []string `json:"imageUrls"` // URLs
	Origin      *string  `json:"originCountryCode"`
}

// O WhatsApp guarda preço em milésimos (199.90 → "199900"), como o priceAmount1000.
func bizPrice(v float64) string { return strconv.FormatInt(int64(math.Round(v*1000)), 10) }

func (in bizProductInput) productInfo(images []string, create bool) map[string]any {
	pi := map[string]any{}
	set := func(k string, v *string) {
		if v != nil {
			pi[k] = *v
		}
	}
	set("name", in.Name)
	set("description", in.Description)
	set("url", in.URL)
	set("retailer_id", in.RetailerID)
	if in.Currency != nil {
		pi["currency"] = strings.ToUpper(*in.Currency)
	}
	if in.Price != nil {
		pi["price"] = bizPrice(*in.Price)
	}
	if in.SalePrice != nil && *in.SalePrice > 0 {
		pi["sale_price"] = bizPrice(*in.SalePrice)
	}
	if in.IsHidden != nil {
		pi["is_hidden"] = *in.IsHidden
	} else if create {
		pi["is_hidden"] = false
	}
	if len(images) > 0 {
		imgs := make([]map[string]string, 0, len(images))
		for _, u := range images {
			imgs = append(imgs, map[string]string{"url": u})
		}
		pi["media"] = map[string]any{"image": imgs}
	}
	if create {
		if in.Origin != nil && strings.TrimSpace(*in.Origin) != "" {
			pi["compliance_info"] = map[string]string{"country_code_origin": strings.ToUpper(strings.TrimSpace(*in.Origin))}
		} else {
			pi["compliance_category"] = "COUNTRY_ORIGIN_EXEMPT"
		}
	}
	return pi
}

func (s *Session) bizProductImages(ctx context.Context, in bizProductInput) ([]string, error) {
	var out []string
	for _, b64 := range in.Images {
		data, err := fetchMedia(b64, "")
		if err != nil {
			return nil, fmt.Errorf("imagem base64 inválida: %w", err)
		}
		u, err := s.uploadProductImage(ctx, data)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	for _, src := range in.ImageURLs {
		if strings.Contains(src, ".whatsapp.net") {
			out = append(out, src)
			continue
		}
		data, err := fetchMedia("", src)
		if err != nil {
			return nil, fmt.Errorf("imagem %s: %w", src, err)
		}
		u, err := s.uploadProductImage(ctx, data)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

func (s *Session) bizOwnJID() (string, error) {
	if s.client.Store.ID == nil {
		return "", errors.New("sessão não pareada")
	}
	return s.client.Store.ID.ToNonAD().String(), nil
}

// bizNoCatalog: erros do GraphQL quando a conta Business ainda não tem catálogo.
func bizNoCatalog(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "2498049") || strings.Contains(m, "2498052")
}

// bizJIDCandidates: para as mutations o WhatsApp identifica a conta pelo LID
// (validado: com o telefone dá "Bad Request Error while getting catalog"); o
// telefone fica de reserva. A leitura do catálogo aceita o telefone.
func (s *Session) bizJIDCandidates(pn string) []string {
	if lid := s.client.Store.LID; !lid.IsEmpty() {
		return []string{lid.ToNonAD().String(), pn}
	}
	return []string{pn}
}

// bizMutate roda a mutation tentando cada biz_jid candidato até uma dar certo.
// Devolve o erro mais informativo (o que não for "while getting catalog").
func (s *Session) bizMutate(ctx context.Context, pn, docID string, vars func(bizJID string) map[string]any) (map[string]json.RawMessage, error) {
	var data map[string]json.RawMessage
	var err, best error
	for _, bj := range s.bizJIDCandidates(pn) {
		data, err = s.bizGraphQL(ctx, docID, vars(bj))
		if err == nil {
			return data, nil
		}
		s.log.Info("mutation do catálogo recusada", "doc", docID, "biz_jid", bj, "err", err)
		if best == nil || bizNoCatalog(best) {
			best = err
		}
	}
	return data, best
}

// bizFindProduct procura no catálogo um produto pelo retailerId (ou nome).
func (s *Session) bizFindProduct(ctx context.Context, pn, retailerID, name string) (json.RawMessage, bool) {
	data, err := s.bizGraphQL(ctx, bizDocFetchCatalog, map[string]any{
		"request": map[string]any{"product_catalog": map[string]any{
			"jid": pn, "limit": "100", "width": "100", "height": "100", "allow_shop_source": false,
		}, "platform": "WEB"},
	})
	if err != nil {
		return nil, false
	}
	var cat struct {
		ProductCatalog struct {
			Products []json.RawMessage `json:"products"`
		} `json:"product_catalog"`
	}
	if json.Unmarshal(data["xfb_whatsapp_catalog"], &cat) != nil {
		return nil, false
	}
	for _, raw := range cat.ProductCatalog.Products {
		var p struct {
			Name       string  `json:"name"`
			RetailerID *string `json:"retailer_id"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		if (retailerID != "" && p.RetailerID != nil && *p.RetailerID == retailerID) || (retailerID == "" && p.Name == name) {
			return raw, true
		}
	}
	return nil, false
}

// bizResult escreve a resposta: 200 com o nó de dados, ou 502 com o erro.
func bizResult(w http.ResponseWriter, data map[string]json.RawMessage, key string, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if v, ok := data[key]; ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(v)
		return
	}
	writeJSON(w, http.StatusOK, data)
}

// GET /api/sessions/{sid}/catalog?limit=&cursor=  (catálogo da própria conta Business)
func (s *server) handleGetCatalog(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	limit := "10"
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = strconv.Itoa(v)
	}
	pc := map[string]any{"jid": jid, "limit": limit, "width": "100", "height": "100", "allow_shop_source": false}
	if c := r.URL.Query().Get("cursor"); c != "" {
		pc["after"] = c
	}
	data, err := sess.bizGraphQL(r.Context(), bizDocFetchCatalog, map[string]any{
		"request": map[string]any{"product_catalog": pc, "platform": "WEB"},
	})
	bizResult(w, data, "xfb_whatsapp_catalog", err)
}

// POST /api/sessions/{sid}/catalog/products → cadastra no catálogo da conta Business.
func (s *server) handleCreateProduct(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var in bizProductInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payload inválido"})
		return
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name obrigatório"})
		return
	}
	if in.Price == nil || *in.Price < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "price obrigatório (em reais, ex.: 199.90)"})
		return
	}
	if in.Currency == nil || strings.TrimSpace(*in.Currency) == "" {
		c := "BRL"
		in.Currency = &c
	}
	if len(in.Images)+len(in.ImageURLs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "envie ao menos uma foto (images base64 ou imageUrls)"})
		return
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	imgs, err := sess.bizProductImages(r.Context(), in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	info := in.productInfo(imgs, true)
	data, err := sess.bizMutate(r.Context(), jid, bizDocAddProduct, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"product": map[string]any{
			"biz_jid": bj, "width": 100, "height": 100, "product_info": info,
		}}}
	})
	if err != nil && strings.Contains(err.Error(), "2498055") {
		// "erro interno" do GraphQL vem mesmo com o produto gravado (validado):
		// confirma no catálogo e devolve o produto.
		rid, name := "", ""
		if in.RetailerID != nil {
			rid = *in.RetailerID
		}
		name = *in.Name
		if p, ok := sess.bizFindProduct(r.Context(), jid, rid, name); ok {
			sess.log.Info("produto cadastrado no catálogo (confirmado após erro interno do GraphQL)")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(p)
			return
		}
	}
	if err == nil {
		sess.log.Info("produto cadastrado no catálogo")
	}
	bizResult(w, data, "xfb_whatsapp_catalog_add_product", err)
}

// PUT /api/sessions/{sid}/catalog/products/{id} → edita (campos ausentes ficam como estão).
func (s *server) handleUpdateProduct(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var in bizProductInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payload inválido"})
		return
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	imgs, err := sess.bizProductImages(r.Context(), in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	info := in.productInfo(imgs, false)
	data, err := sess.bizMutate(r.Context(), jid, bizDocEditProduct, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"product": map[string]any{
			"biz_jid": bj, "product_id": r.PathValue("id"), "width": "100", "height": "100",
			"product_info": info,
		}}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_edit_product", err)
}

// DELETE /api/sessions/{sid}/catalog/products/{id}  (outros ids: ?ids=a,b)
func (s *server) handleDeleteProduct(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	ids := []string{strings.TrimSpace(r.PathValue("id"))}
	for _, x := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if x = strings.TrimSpace(x); x != "" {
			ids = append(ids, x)
		}
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocDeleteProd, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"biz_jid": bj, "product_ids": ids}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_delete_product", err)
}

// GET /api/sessions/{sid}/catalog/products/{id} → um produto do catálogo, com a
// situação da análise do WhatsApp em status_info.status (APPROVED, NO_REVIEW,
// PENDING, REJECTED...). Procura por id ou, com ?by=retailerId, pelo código.
func (s *server) handleGetProduct(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	raw, err := sess.bizLookupProduct(r.Context(), jid, strings.TrimSpace(r.PathValue("id")), r.URL.Query().Get("by") == "retailerId")
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if raw != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "produto não encontrado no catálogo"})
}

// bizLookupProduct procura um produto no catálogo de jid por id (ou retailerId).
// Devolve nil, nil quando não acha.
func (s *Session) bizLookupProduct(ctx context.Context, jid, want string, byRetailer bool) (json.RawMessage, error) {
	after := ""
	for page := 0; page < 20; page++ { // até 2000 produtos
		pc := map[string]any{"jid": jid, "limit": "100", "width": "100", "height": "100", "allow_shop_source": false}
		if after != "" {
			pc["after"] = after
		}
		data, err := s.bizGraphQL(ctx, bizDocFetchCatalog, map[string]any{
			"request": map[string]any{"product_catalog": pc, "platform": "WEB"},
		})
		if err != nil {
			return nil, err
		}
		var cat struct {
			ProductCatalog struct {
				Products []json.RawMessage `json:"products"`
				Paging   struct {
					After string `json:"after"`
				} `json:"paging"`
			} `json:"product_catalog"`
		}
		_ = json.Unmarshal(data["xfb_whatsapp_catalog"], &cat)
		for _, raw := range cat.ProductCatalog.Products {
			var p struct {
				ID         string  `json:"id"`
				RetailerID *string `json:"retailer_id"`
			}
			if json.Unmarshal(raw, &p) != nil {
				continue
			}
			if (!byRetailer && p.ID == want) || (byRetailer && p.RetailerID != nil && *p.RetailerID == want) {
				return raw, nil
			}
		}
		after = cat.ProductCatalog.Paging.After
		if after == "" || len(cat.ProductCatalog.Products) == 0 {
			break
		}
	}
	return nil, nil
}

// bizCatalogProduct: campos do produto do catálogo usados no card nativo.
type bizCatalogProduct struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Price       *string `json:"price"`
	SalePrice   *string `json:"sale_price"`
	Currency    *string `json:"currency"`
	RetailerID  *string `json:"retailer_id"`
	URL         *string `json:"url"`
	Media       struct {
		Images []struct {
			Original string `json:"original_image_url"`
		} `json:"images"`
	} `json:"media"`
}

// ---- coleções, visibilidade, carrinho (fluxo do dono, doc_ids do WA Web via Cobalt) ----

const (
	bizDocFetchColl      = "9687699931342731"
	bizDocCreateColl     = "29361942130088470"
	bizDocUpdateColl     = "24486970300891371"
	bizDocDeleteColl     = "29970196299234260"
	bizDocVisibility     = "9665162096898581"
	bizDocCommerceConfig = "9797519763673469"
)

// bizSessionID: id de sessão de edição do catálogo (o WA Web agrupa as edições por ele).
func bizSessionID() string { return uuid.NewString() }

func (s *server) bizSession(w http.ResponseWriter, r *http.Request) (*Session, string, bool) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return nil, "", false
	}
	jid, err := sess.bizOwnJID()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return nil, "", false
	}
	return sess, jid, true
}

// GET /api/sessions/{sid}/catalog/collections
func (s *server) handleGetCollections(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocFetchColl, func(bj string) map[string]any {
		return map[string]any{"request": map[string]any{"collections": map[string]any{
			"biz_jid": bj, "collection_limit": "50", "item_limit": "50", "width": "100", "height": "100",
		}}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_collections", err)
}

// POST /api/sessions/{sid}/catalog/collections {name, productIds[]}
func (s *server) handleCreateCollection(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Name       string   `json:"name"`
		ProductIDs []string `json:"productIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || strings.TrimSpace(b.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name obrigatório"})
		return
	}
	if b.ProductIDs == nil {
		b.ProductIDs = []string{}
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocCreateColl, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"collection": map[string]any{
			"name": b.Name, "product_ids": b.ProductIDs, "biz_jid": bj, "catalog_session_id": bizSessionID(),
		}}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_create_collection", err)
}

// PUT /api/sessions/{sid}/catalog/collections/{id} {name?, addProductIds[], removeProductIds[]}
func (s *server) handleUpdateCollection(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Name   *string  `json:"name"`
		Add    []string `json:"addProductIds"`
		Remove []string `json:"removeProductIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "payload inválido"})
		return
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocUpdateColl, func(bj string) map[string]any {
		c := map[string]any{"id": r.PathValue("id"), "biz_jid": bj, "catalog_session_id": bizSessionID()}
		if b.Name != nil {
			c["name"] = *b.Name
		}
		if len(b.Add) > 0 {
			c["add"] = map[string]any{"ids": b.Add}
		}
		if len(b.Remove) > 0 {
			c["remove"] = map[string]any{"ids": b.Remove}
		}
		return map[string]any{"input": map[string]any{"collection": c}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_update_collection", err)
}

// DELETE /api/sessions/{sid}/catalog/collections/{id}  (outros: ?ids=a,b)
func (s *server) handleDeleteCollection(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	ids := []string{strings.TrimSpace(r.PathValue("id"))}
	for _, x := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if x = strings.TrimSpace(x); x != "" {
			ids = append(ids, x)
		}
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocDeleteColl, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"collections": map[string]any{
			"collection_ids": ids, "biz_jid": bj, "catalog_session_id": bizSessionID(),
		}}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_delete_collections", err)
}

// PUT /api/sessions/{sid}/catalog/products/{id}/visibility {hidden: bool}
// Oculta ou mostra o produto no catálogo (sem apagar).
func (s *server) handleProductVisibility(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	var b struct {
		Hidden *bool `json:"hidden"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Hidden == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "hidden (true/false) obrigatório"})
		return
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocVisibility, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{
			"jid":      bj,
			"products": []map[string]any{{"product_id": r.PathValue("id"), "is_hidden": *b.Hidden}},
		}}
	})
	bizResult(w, data, "xfb_whatsapp_catalog_product_visibility_update", err)
}

// PUT /api/sessions/{sid}/catalog/settings {cartEnabled: bool}
// Liga/desliga o carrinho de compras do catálogo para os clientes.
func (s *server) handleCommerceSettings(w http.ResponseWriter, r *http.Request) {
	sess, jid, ok := s.bizSession(w, r)
	if !ok {
		return
	}
	var b struct {
		CartEnabled *bool `json:"cartEnabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.CartEnabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cartEnabled (true/false) obrigatório"})
		return
	}
	data, err := sess.bizMutate(r.Context(), jid, bizDocCommerceConfig, func(bj string) map[string]any {
		return map[string]any{"input": map[string]any{"biz_jid": bj, "cart_enabled": *b.CartEnabled}}
	})
	bizResult(w, data, "xfb_whatsapp_smb_commerce_settings", err)
}

// ---- pedidos ----

// POST /api/sessions/{sid}/orders/{orderId}/charge → aceita o pedido do cliente
// mandando a cobrança (review_and_pay) ligada a ele, como o "Aceitar pedido" do app.
// Corpo: {to, items:[{productId, name, amount, quantity}], key?, keyType?,
// merchantName?, reference?, body?, footer?}. Sem key: cobrança sem meio de pagamento.
func (s *server) handleOrderCharge(w http.ResponseWriter, r *http.Request) {
	sess := s.pairedSession(w, r.PathValue("sid"))
	if sess == nil {
		return
	}
	var b struct {
		To           string          `json:"to"`
		Items        []pixChargeItem `json:"items"`
		Key          string          `json:"key"`
		KeyType      string          `json:"keyType"`
		MerchantName string          `json:"merchantName"`
		Reference    string          `json:"reference"`
		Body         string          `json:"body"`
		Footer       string          `json:"footer"`
		Currency     string          `json:"currency"` // só BRL (Pix)
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || strings.TrimSpace(b.To) == "" || len(b.Items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to e items obrigatórios"})
		return
	}
	if err := pixCurrencyCheck(b.Currency); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.sendPixCharge(sess, w, r, pixChargeReq{
		To: b.To, Key: b.Key, KeyType: b.KeyType, MerchantName: b.MerchantName,
		Reference: b.Reference, Body: b.Body, Footer: b.Footer, Items: b.Items,
		OrderRequestID: r.PathValue("orderId"),
	})
}

func nodeText(n *waBinary.Node, tag string) string {
	if n == nil {
		return ""
	}
	c, ok := n.GetOptionalChildByTag(tag)
	if !ok {
		return ""
	}
	return nodeContentString(c)
}

func priceFrom1000(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return v / 1000
}

// orderSummary resume a mensagem de pedido para o webhook (campo order).
func orderSummary(om *waE2E.OrderMessage) map[string]any {
	if om == nil {
		return nil
	}
	out := map[string]any{"orderId": om.GetOrderID(), "token": om.GetToken(), "itemCount": om.GetItemCount()}
	putStr(out, "title", om.GetOrderTitle())
	putStr(out, "message", om.GetMessage())
	putStr(out, "sellerJid", om.GetSellerJID())
	putStr(out, "currency", om.GetTotalCurrencyCode())
	if om.TotalAmount1000 != nil {
		out["total"] = float64(om.GetTotalAmount1000()) / 1000
	}
	if om.Status != nil {
		out["status"] = om.GetStatus().String()
	}
	if om.Surface != nil {
		out["surface"] = om.GetSurface().String()
	}
	return out
}

// orderUpdateSummary lê os botões nativos de pedido/pagamento (review_and_pay =
// cobrança do vendedor; payment_method = confirmação do cliente; order_status =
// atualização de status) e devolve um resumo para o webhook (campo orderUpdate).
func orderUpdateSummary(m *waE2E.Message) map[string]any {
	out := orderUpdateFrom(m)
	if out == nil {
		return nil
	}
	// A confirmação do cliente nem sempre repete order_request_id e total (validado
	// 24/11/2026: com cobrança mandada pela API veio sem os dois), mas cita a
	// cobrança: completa a partir da mensagem citada.
	if _, ok := out["orderId"]; !ok || out["total"] == nil {
		if q := m.GetInteractiveMessage().GetContextInfo().GetQuotedMessage(); q != nil {
			if qo := orderUpdateFrom(q); qo != nil {
				for _, k := range []string{"orderId", "total", "currency"} {
					if _, has := out[k]; !has && qo[k] != nil {
						out[k] = qo[k]
					}
				}
			}
		}
	}
	return out
}

func orderUpdateFrom(m *waE2E.Message) map[string]any {
	im := m.GetInteractiveMessage()
	if im == nil || im.GetNativeFlowMessage() == nil {
		return nil
	}
	for _, btn := range im.GetNativeFlowMessage().GetButtons() {
		name := btn.GetName()
		if name != "review_and_pay" && name != "payment_method" && name != "order_status" {
			continue
		}
		var p struct {
			OrderRequestID string `json:"order_request_id"`
			ReferenceID    string `json:"reference_id"`
			PaymentMethod  string `json:"payment_method"`
			PaymentTS      int64  `json:"payment_timestamp"`
			Currency       string `json:"currency"`
			Total          *struct {
				Value  float64 `json:"value"`
				Offset float64 `json:"offset"`
			} `json:"total_amount"`
			Order struct {
				Status string `json:"status"`
				Items  []struct {
					ProductID string `json:"product_id"`
					Name      string `json:"name"`
					Quantity  int    `json:"quantity"`
					Amount    struct {
						Value  float64 `json:"value"`
						Offset float64 `json:"offset"`
					} `json:"amount"`
				} `json:"items"`
			} `json:"order"`
		}
		if json.Unmarshal([]byte(btn.GetButtonParamsJSON()), &p) != nil {
			return map[string]any{"type": name}
		}
		kind := map[string]string{"review_and_pay": "charge", "payment_method": "payment", "order_status": "status"}[name]
		out := map[string]any{"type": kind}
		putStr(out, "orderId", p.OrderRequestID)
		putStr(out, "referenceId", p.ReferenceID)
		putStr(out, "status", p.Order.Status)
		putStr(out, "paymentMethod", p.PaymentMethod)
		putStr(out, "currency", p.Currency)
		if p.PaymentTS > 0 {
			out["paymentTimestamp"] = p.PaymentTS * 1000
		}
		if p.Total != nil && p.Total.Offset > 0 {
			out["total"] = p.Total.Value / p.Total.Offset
		}
		if len(p.Order.Items) > 0 {
			items := make([]map[string]any, 0, len(p.Order.Items))
			for _, it := range p.Order.Items {
				x := map[string]any{"name": it.Name, "quantity": it.Quantity}
				putStr(x, "productId", it.ProductID)
				if it.Amount.Offset > 0 {
					x["amount"] = it.Amount.Value / it.Amount.Offset
				}
				items = append(items, x)
			}
			out["items"] = items
		}
		return out
	}
	return nil
}

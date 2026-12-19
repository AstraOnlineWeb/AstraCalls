package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"image"
	"image/color"
	_ "image/gif" // formatos aceitos na og:image
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Prévia de link (título, descrição e miniatura do Open Graph) nas mensagens de
// texto que saem do Chatwoot. No WhatsApp quem monta a prévia é o aparelho que
// ENVIA: ele busca a página e manda os campos junto; quem recebe não busca nada.
// Sem isto, todo link enviado pelo Chatwoot chegava como texto puro.
//
// O link vem do texto do atendente, então a busca usa a guarda anti-SSRF
// (guardedMediaHTTP), tem prazo curto e contexto próprio: se falhar ou demorar,
// a mensagem sai sem prévia, como antes. WACALLS_LINK_PREVIEW=0 desliga.

const (
	linkPreviewTimeout  = 3 * time.Second // o Chatwoot espera a resposta do webhook
	linkPreviewMaxHTML  = 512 << 10       // as tags og ficam no <head>
	linkPreviewMaxImage = 5 << 20
	linkPreviewMaxPix   = 20_000_000 // não decodifica imagem gigante (memória)
	linkPreviewThumb    = 192        // lado maior da miniatura, em px
	linkPreviewImage    = 800        // lado maior da foto grande (enviada como mídia)
	linkPreviewAPITime  = 10 * time.Second
	linkPreviewMaxTitle = 200
	linkPreviewMaxDesc  = 300
)

// Com agente de navegador comum, sites como o Instagram não entregam as tags og;
// com o do WhatsApp entregam, e é justamente o papel do WhatsApp que a ponte faz aqui.
const linkPreviewUA = "WhatsApp/2.24.20.80 A"

var (
	linkPreviewEnabled = os.Getenv("WACALLS_LINK_PREVIEW") != "0"
	linkPreviewHTTP    = guardedMediaHTTP

	urlInText = regexp.MustCompile(`https?://[^\s<>"']+`)
	metaTag   = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	metaAttr  = regexp.MustCompile(`(?is)\b(property|name|content)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	titleTag  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

type linkPreview struct {
	URL, Title, Description string
	Thumbnail               []byte // JPEG pequeno, vai dentro da mensagem; vazio quando a imagem não veio
	Image                   []byte // JPEG maior, enviado como mídia: é a foto grande da prévia
	ImageW, ImageH          int
}

// firstURL devolve o primeiro link http(s) do texto, sem a pontuação final nem
// os marcadores de formatação do WhatsApp (*negrito*, _itálico_, ~riscado~).
func firstURL(text string) string {
	return strings.TrimRight(urlInText.FindString(text), ".,;:!?)]}*_~")
}

// ogTags lê og:title, og:description e og:image de um HTML, com reservas
// (twitter:*, description e <title>).
func ogTags(page string) (title, desc, img string) {
	tags := map[string]string{}
	for _, tag := range metaTag.FindAllString(page, -1) {
		var key, content string
		hasContent := false
		for _, a := range metaAttr.FindAllStringSubmatch(tag, -1) {
			v := a[2] + a[3]
			if strings.EqualFold(a[1], "content") {
				content, hasContent = v, true
			} else {
				key = strings.ToLower(strings.TrimSpace(v))
			}
		}
		if _, seen := tags[key]; key != "" && hasContent && !seen {
			tags[key] = strings.TrimSpace(html.UnescapeString(content))
		}
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := tags[k]; v != "" {
				return v
			}
		}
		return ""
	}
	title = pick("og:title", "twitter:title")
	if title == "" {
		if m := titleTag.FindStringSubmatch(page); m != nil {
			title = strings.TrimSpace(html.UnescapeString(m[1]))
		}
	}
	desc = pick("og:description", "twitter:description", "description")
	img = pick("og:image", "og:image:url", "og:image:secure_url", "twitter:image")
	return title, desc, img
}

// clip corta em n caracteres (runas), com reticências.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// linkPreviewGet baixa até limite bytes e devolve também a URL final (depois de
// redirects) e o Content-Type.
func linkPreviewGet(ctx context.Context, hc *http.Client, raw, accept string, limite int64) ([]byte, *neturl.URL, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, nil, "", err
	}
	req.Header.Set("User-Agent", linkPreviewUA)
	req.Header.Set("Accept", accept)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limite))
	if err != nil {
		return nil, nil, "", err
	}
	return data, resp.Request.URL, resp.Header.Get("Content-Type"), nil
}

// fetchLinkPreview busca a página e a og:image. Sem título não há prévia (erro);
// falha só na imagem mantém a prévia sem miniatura.
func fetchLinkPreview(ctx context.Context, hc *http.Client, raw string) (*linkPreview, error) {
	if err := validateUserURL(raw); err != nil {
		return nil, err
	}
	page, final, ctype, err := linkPreviewGet(ctx, hc, raw, "text/html,application/xhtml+xml", linkPreviewMaxHTML)
	if err != nil {
		return nil, err
	}
	if ctype != "" && !strings.Contains(strings.ToLower(ctype), "html") {
		return nil, fmt.Errorf("não é página HTML (%s)", ctype)
	}
	title, desc, img := ogTags(string(page))
	if title == "" {
		return nil, errors.New("página sem título")
	}
	p := &linkPreview{URL: raw, Title: clip(title, linkPreviewMaxTitle), Description: clip(desc, linkPreviewMaxDesc)}
	p.loadImage(ctx, hc, final, img)
	return p, nil
}

// loadImage baixa a imagem da prévia (relativa a base) e gera a miniatura e a
// foto grande. Falha deixa a prévia sem imagem.
func (p *linkPreview) loadImage(ctx context.Context, hc *http.Client, base *neturl.URL, img string) {
	if img == "" {
		return
	}
	u, err := neturl.Parse(img)
	if err != nil {
		return
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if validateUserURL(u.String()) != nil {
		return
	}
	data, _, _, err := linkPreviewGet(ctx, hc, u.String(), "image/*", linkPreviewMaxImage)
	if err != nil {
		return
	}
	p.Thumbnail, _ = jpegThumbnail(data, linkPreviewThumb)
	if big, w, h, err := jpegResize(data, linkPreviewImage, 85); err == nil {
		p.Image, p.ImageW, p.ImageH = big, w, h
	}
}

// jpegThumbnail reduz a imagem (média por área) para caber em lado x lado e
// grava em JPEG. Transparência vira fundo branco.
func jpegThumbnail(data []byte, lado int) ([]byte, error) {
	out, _, _, err := jpegResize(data, lado, 75)
	return out, err
}

// jpegResize é o jpegThumbnail com qualidade escolhida e as dimensões finais.
func jpegResize(data []byte, lado, quality int) ([]byte, int, int, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > linkPreviewMaxPix {
		return nil, 0, 0, fmt.Errorf("imagem fora do limite (%dx%d)", cfg.Width, cfg.Height)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	tw, th := w, h
	if w > lado || h > lado {
		if w >= h {
			tw, th = lado, max(1, h*lado/w)
		} else {
			tw, th = max(1, w*lado/h), lado
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := 0; y < th; y++ {
		y0, y1 := b.Min.Y+y*h/th, b.Min.Y+(y+1)*h/th
		y1 = max(y1, y0+1)
		for x := 0; x < tw; x++ {
			x0, x1 := b.Min.X+x*w/tw, b.Min.X+(x+1)*w/tw
			x1 = max(x1, x0+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA() // pré-multiplicado
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			fundo := 0xffff - a/n // o que falta de opacidade vira branco
			dst.Set(x, y, color.RGBA64{uint16(r/n + fundo), uint16(g/n + fundo), uint16(bl/n + fundo), 0xffff})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), tw, th, nil
}

// linkPreviewMessage monta o texto com a prévia (e a citação, se houver).
func linkPreviewMessage(text string, p *linkPreview, ci *waE2E.ContextInfo) *waE2E.Message {
	ext := &waE2E.ExtendedTextMessage{
		Text:        proto.String(text),
		MatchedText: proto.String(p.URL),
		Title:       proto.String(p.Title),
		PreviewType: waE2E.ExtendedTextMessage_NONE.Enum(),
		ContextInfo: ci,
	}
	if p.Description != "" {
		ext.Description = proto.String(p.Description)
	}
	if len(p.Thumbnail) > 0 {
		ext.JPEGThumbnail = p.Thumbnail
	}
	return &waE2E.Message{ExtendedTextMessage: ext}
}

// linkPreviewUpload sobe a foto grande da prévia (mídia "link thumbnail") e a
// liga à mensagem: sem isso o WhatsApp mostra só a miniatura pequena ao lado do
// título. Falha mantém a miniatura.
func (s *Session) linkPreviewUpload(ctx context.Context, msg *waE2E.Message, p *linkPreview) {
	ext := msg.GetExtendedTextMessage()
	if ext == nil || len(p.Image) == 0 || s.client == nil {
		return
	}
	up, err := s.client.Upload(ctx, p.Image, whatsmeow.MediaLinkThumbnail)
	if err != nil {
		s.log.Info("prévia de link sem foto grande", "err", err)
		return
	}
	ext.ThumbnailDirectPath = proto.String(up.DirectPath)
	ext.ThumbnailSHA256 = up.FileSHA256
	ext.ThumbnailEncSHA256 = up.FileEncSHA256
	ext.MediaKey = up.MediaKey
	ext.MediaKeyTimestamp = proto.Int64(time.Now().Unix())
	ext.ThumbnailWidth = proto.Uint32(uint32(p.ImageW))
	ext.ThumbnailHeight = proto.Uint32(uint32(p.ImageH))
	if len(ext.JPEGThumbnail) == 0 {
		ext.JPEGThumbnail = p.Thumbnail
	}
}

// fetchPreviewLogged busca a prévia e, se falhar, loga só o host (o caminho e a
// query do link podem ter dado do cliente). nil = sem prévia.
func (s *Session) fetchPreviewLogged(ctx context.Context, raw, origem string) *linkPreview {
	p, err := fetchLinkPreview(ctx, linkPreviewHTTP, raw)
	if err != nil {
		var ue *neturl.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		host := ""
		if u, perr := neturl.Parse(raw); perr == nil {
			host = u.Hostname()
		}
		s.log.Info(origem+": link sem prévia", "host", host, "err", err)
		return nil
	}
	return p
}

// linkPreviewFor busca a prévia do primeiro link do texto que sai do Chatwoot.
// Devolve nil quando está desligada, quando não há link ou quando a busca falha
// (a mensagem segue sem prévia).
func (s *Session) linkPreviewFor(ctx context.Context, text string) *linkPreview {
	if !linkPreviewEnabled {
		return nil
	}
	raw := firstURL(text)
	if raw == "" {
		return nil
	}
	return s.fetchPreviewLogged(ctx, raw, "chatwoot->wa")
}

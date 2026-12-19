package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func TestFirstURL(t *testing.T) {
	// pares {texto, link esperado}
	cases := [][2]string{
		{"📸 Saiu no Instagram: Confraternização\nhttps://www.instagram.com/p/DginHnCjL3C/", "https://www.instagram.com/p/DginHnCjL3C/"},
		{"veja https://exemplo.com.br/a?b=1. e depois", "https://exemplo.com.br/a?b=1"},
		{"*https://exemplo.com*", "https://exemplo.com"},
		{"(http://exemplo.com/x)", "http://exemplo.com/x"},
		{"dois: https://um.com e https://dois.com", "https://um.com"},
		{"sem link aqui, só www.exemplo.com", ""},
	}
	for _, c := range cases {
		if got := firstURL(c[0]); got != c[1] {
			t.Errorf("firstURL(%q) = %q, quer %q", c[0], got, c[1])
		}
	}
}

func TestOgTags(t *testing.T) {
	page := `<html><head><title>Reserva</title>
<meta content="Título &amp; cia" property="og:title">
<meta property='og:description' content='Descrição &quot;boa&quot;'>
<meta name="description" content="não usar">
<meta property="og:image" content="/img.png" />
</head></html>`
	title, desc, img := ogTags(page)
	if title != "Título & cia" || desc != `Descrição "boa"` || img != "/img.png" {
		t.Fatalf("ogTags = %q, %q, %q", title, desc, img)
	}
	// sem og: cai no <title> e na description comum
	title, desc, img = ogTags(`<title> Só o título </title><meta name="description" content="desc comum">`)
	if title != "Só o título" || desc != "desc comum" || img != "" {
		t.Fatalf("reserva = %q, %q, %q", title, desc, img)
	}
}

func pngDe(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// servidor de teste com uma página e a imagem dela; img vazio = 404 na imagem.
func paginaDeTeste(t *testing.T, ctype, corpo string, img []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/post":
			if ua := r.Header.Get("User-Agent"); ua != linkPreviewUA {
				t.Errorf("User-Agent = %q", ua)
			}
			w.Header().Set("Content-Type", ctype)
			io.WriteString(w, corpo)
		case "/img.png":
			if len(img) == 0 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(img)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const paginaOG = `<html><head><meta property="og:title" content="Confraternização geral">
<meta property="og:description" content="Sábado, 12/12, a partir das 10h">
<meta property="og:image" content="/img.png"></head></html>`

func TestFetchLinkPreview(t *testing.T) {
	srv := paginaDeTeste(t, "text/html; charset=utf-8", paginaOG, pngDe(t, 640, 480, color.NRGBA{20, 40, 120, 255}))
	p, err := fetchLinkPreview(context.Background(), srv.Client(), srv.URL+"/post")
	if err != nil {
		t.Fatal(err)
	}
	if p.URL != srv.URL+"/post" || p.Title != "Confraternização geral" || p.Description != "Sábado, 12/12, a partir das 10h" {
		t.Fatalf("prévia = %+v", p)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(p.Thumbnail))
	if err != nil {
		t.Fatalf("miniatura não é JPEG: %v", err)
	}
	if cfg.Width != 192 || cfg.Height != 144 {
		t.Fatalf("miniatura %dx%d, quer 192x144 (mesma proporção, lado maior 192)", cfg.Width, cfg.Height)
	}
	// foto grande: imagem menor que o limite fica no tamanho original
	big, err := jpeg.DecodeConfig(bytes.NewReader(p.Image))
	if err != nil || big.Width != 640 || big.Height != 480 || p.ImageW != 640 || p.ImageH != 480 {
		t.Fatalf("foto grande %dx%d (%dx%d) err=%v, quer 640x480", big.Width, big.Height, p.ImageW, p.ImageH, err)
	}
}

func TestFetchLinkPreviewFotoGrandeReduzida(t *testing.T) {
	srv := paginaDeTeste(t, "text/html", paginaOG, pngDe(t, 1600, 900, color.NRGBA{200, 90, 60, 255}))
	p, err := fetchLinkPreview(context.Background(), srv.Client(), srv.URL+"/post")
	if err != nil {
		t.Fatal(err)
	}
	if p.ImageW != linkPreviewImage || p.ImageH != 450 {
		t.Fatalf("foto grande %dx%d, quer %dx450", p.ImageW, p.ImageH, linkPreviewImage)
	}
}

func TestFetchLinkPreviewSemImagemMantemTitulo(t *testing.T) {
	srv := paginaDeTeste(t, "text/html", paginaOG, nil)
	p, err := fetchLinkPreview(context.Background(), srv.Client(), srv.URL+"/post")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Confraternização geral" || len(p.Thumbnail) != 0 {
		t.Fatalf("prévia = %+v", p)
	}
}

func TestFetchLinkPreviewRecusa(t *testing.T) {
	semTitulo := paginaDeTeste(t, "text/html", `<html><body>nada</body></html>`, nil)
	if _, err := fetchLinkPreview(context.Background(), semTitulo.Client(), semTitulo.URL+"/post"); err == nil {
		t.Error("página sem título deveria ficar sem prévia")
	}
	arquivo := paginaDeTeste(t, "application/pdf", "%PDF-1.4", nil)
	if _, err := fetchLinkPreview(context.Background(), arquivo.Client(), arquivo.URL+"/post"); err == nil {
		t.Error("arquivo que não é HTML deveria ficar sem prévia")
	}
	if _, err := fetchLinkPreview(context.Background(), http.DefaultClient, "file:///etc/passwd"); err == nil {
		t.Error("esquema fora de http/https deveria ser recusado")
	}
}

// Com o cliente de produção (guarda anti-SSRF), endereço interno é recusado no dial.
func TestFetchLinkPreviewBloqueiaRedeInterna(t *testing.T) {
	srv := paginaDeTeste(t, "text/html", paginaOG, nil) // escuta em 127.0.0.1
	_, err := fetchLinkPreview(context.Background(), guardedMediaHTTP, srv.URL+"/post")
	if err == nil || !strings.Contains(err.Error(), "bloqueado") {
		t.Fatalf("esperava bloqueio de rede interna, veio %v", err)
	}
}

func TestJPEGThumbnailTransparenteViraBranco(t *testing.T) {
	out, err := jpegThumbnail(pngDe(t, 10, 10, color.NRGBA{0, 0, 0, 0}), 192)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 10 || b.Dy() != 10 {
		t.Fatalf("imagem pequena não deveria mudar de tamanho: %v", b)
	}
	r, g, b, _ := img.At(5, 5).RGBA()
	if r < 0xf000 || g < 0xf000 || b < 0xf000 {
		t.Fatalf("transparente deveria virar branco, veio %x %x %x", r, g, b)
	}
}

func TestLinkPreviewMessage(t *testing.T) {
	p := &linkPreview{URL: "https://www.instagram.com/p/X/", Title: "Título", Description: "Desc", Thumbnail: []byte{0xff, 0xd8}}
	cita := &waE2E.ContextInfo{StanzaID: proto.String("ABC")}
	texto := "*Everton*\nveja https://www.instagram.com/p/X/"
	m := linkPreviewMessage(texto, p, cita).GetExtendedTextMessage()
	if m.GetText() != texto || m.GetMatchedText() != p.URL || !strings.Contains(m.GetText(), m.GetMatchedText()) {
		t.Fatalf("texto/link: %q / %q", m.GetText(), m.GetMatchedText())
	}
	if m.GetTitle() != "Título" || m.GetDescription() != "Desc" || !bytes.Equal(m.GetJPEGThumbnail(), p.Thumbnail) {
		t.Fatalf("prévia: %q %q %v", m.GetTitle(), m.GetDescription(), m.GetJPEGThumbnail())
	}
	if m.GetPreviewType() != waE2E.ExtendedTextMessage_NONE || m.GetContextInfo().GetStanzaID() != "ABC" {
		t.Fatalf("tipo/citação: %v %q", m.GetPreviewType(), m.GetContextInfo().GetStanzaID())
	}
	// sem descrição nem miniatura: os campos ficam nil, não com valor vazio
	m = linkPreviewMessage("https://a.com", &linkPreview{URL: "https://a.com", Title: "A"}, nil).GetExtendedTextMessage()
	if m.Description != nil || m.JPEGThumbnail != nil || m.ContextInfo != nil {
		t.Fatalf("campos opcionais deveriam ficar nil: %+v", m)
	}
}

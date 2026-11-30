package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPMoneyCatalogOut(t *testing.T) {
	var v any
	_ = json.Unmarshal([]byte(`{"product_catalog":{"products":[
		{"id":"1","name":"Camiseta","currency":"BRL","price":"250000","sale_price":null},
		{"id":"2","name":"Caixa","currency":"USD","price":"199900","sale_price":"149990"}]}}`), &v)
	out := mcpCatalogMoneyOut(v).(map[string]any)
	ps := out["product_catalog"].(map[string]any)["products"].([]any)
	p1, p2 := ps[0].(map[string]any), ps[1].(map[string]any)
	pr := p1["price"].(map[string]any)
	if pr["amount"] != 250.0 || pr["currency"] != "BRL" || p1["priceAmount1000"] != int64(250000) || p1["salePrice"] != nil {
		t.Fatalf("p1: %v", p1)
	}
	if _, raw := p1["sale_price"]; raw {
		t.Fatal("sale_price bruto não pode ficar")
	}
	sp := p2["salePrice"].(map[string]any)
	if p2["price"].(map[string]any)["amount"] != 199.9 || sp["amount"] != 149.99 || sp["currency"] != "USD" || p2["salePriceAmount1000"] != int64(149990) {
		t.Fatalf("p2: %v", p2)
	}
}

func TestMCPMoneyProductIn(t *testing.T) {
	tl, _ := mcpFindTool("create_product")
	c, err := tl.Build(mcpArgs{"name": "Tenda", "price": map[string]any{"amount": 250.0, "currency": "brl"}, "salePrice": map[string]any{"amount": "199,90"}})
	b, _ := c.Body.(map[string]any)
	if err != nil || b["price"] != 250.0 || b["salePrice"] != 199.9 || b["currency"] != "BRL" {
		t.Fatalf("create: %v %v", b, err)
	}
	if _, err := tl.Build(mcpArgs{"name": "X", "price": map[string]any{"amount": 1.0, "currency": "BRL"}, "salePrice": map[string]any{"amount": 1.0, "currency": "USD"}}); err == nil {
		t.Fatal("moedas diferentes deveriam falhar")
	}
	if _, err := tl.Build(mcpArgs{"name": "X", "price": map[string]any{"amount": "abc"}}); err == nil {
		t.Fatal("amount inválido deveria falhar")
	}
	if _, err := tl.Build(mcpArgs{"name": "X"}); err == nil {
		t.Fatal("price obrigatório")
	}
}

func TestMCPMoneyPix(t *testing.T) {
	tl, _ := mcpFindTool("send_pix")
	c, err := tl.Build(mcpArgs{"to": "5561", "key": "k", "amount": map[string]any{"amount": 250.0, "currency": "BRL"}})
	b, _ := c.Body.(map[string]any)
	if err != nil || b["amount"] != 250.0 || b["currency"] != "BRL" {
		t.Fatalf("pix: %v %v", b, err)
	}
	_, err = tl.Build(mcpArgs{"to": "5561", "key": "k", "amount": map[string]any{"amount": 10.0, "currency": "USD"}})
	if err == nil || !strings.Contains(err.Error(), "Pix só liquida em reais") {
		t.Fatalf("USD deveria ser recusado: %v", err)
	}
	if _, err := tl.Build(mcpArgs{"to": "5561", "key": "k", "amount": 10.0, "currency": "EUR"}); err == nil {
		t.Fatal("EUR deveria ser recusado")
	}
	oc, _ := mcpFindTool("charge_order")
	c, err = oc.Build(mcpArgs{"orderId": "O1", "to": "5561", "items": []any{
		map[string]any{"name": "Tenda", "quantity": 2.0, "unitPrice": map[string]any{"amount": 250.0, "currency": "BRL"}},
		map[string]any{"name": "Frete", "amount": 30.0},
	}})
	if err != nil {
		t.Fatal(err)
	}
	items := c.Body.(map[string]any)["items"].([]any)
	i0 := items[0].(map[string]any)
	if i0["amount"] != 250.0 || i0["unitPrice"] != nil || items[1].(map[string]any)["amount"] != 30.0 || c.Path != "/orders/O1/charge" {
		t.Fatalf("charge: %+v", c)
	}
	if _, err := oc.Build(mcpArgs{"orderId": "O1", "to": "5561", "items": []any{map[string]any{"name": "x", "unitPrice": map[string]any{"amount": 1.0, "currency": "USD"}}}}); err == nil {
		t.Fatal("item em USD deveria ser recusado")
	}
	if pixCurrencyCheck("brl") != nil || pixCurrencyCheck("") != nil || pixCurrencyCheck("USD") == nil {
		t.Fatal("pixCurrencyCheck")
	}
}

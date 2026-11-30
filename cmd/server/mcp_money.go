package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Valores monetários no MCP: sempre o par {amount, currency}.
//   - amount   = decimal na unidade principal da moeda (250.00 = duzentos e
//     cinquenta reais), nunca centavos nem milésimos;
//   - currency = código ISO 4217 (BRL, USD...).
//
// O WhatsApp guarda preço de catálogo em milésimos ("250000" = R$ 250,00). Nas
// respostas do MCP esse valor bruto continua disponível, mas só em campo com
// nome explícito (priceAmount1000), nunca em "price". A API REST não muda.

const mcpMoneyAmountDesc = "Valor decimal na unidade principal da moeda (ex.: 250.00 = duzentos e cinquenta reais; NÃO use centavos nem milésimos)."

func pMoney(desc string) map[string]any {
	return map[string]any{
		"type":        "object",
		"description": desc + " Formato {amount, currency}.",
		"properties": map[string]any{
			"amount":   map[string]any{"type": "number", "description": mcpMoneyAmountDesc},
			"currency": map[string]any{"type": "string", "description": "Código ISO 4217 (BRL, USD...). Padrão BRL.", "default": "BRL"},
		},
		"required": []string{"amount"},
	}
}

func pPixMoney(desc string) map[string]any {
	m := pMoney(desc + " Pix só liquida em reais: currency deve ser BRL.")
	m["properties"].(map[string]any)["currency"] = map[string]any{"type": "string", "enum": []string{"BRL"}, "default": "BRL", "description": "Só BRL."}
	return m
}

var argPixCurrency = map[string]any{"type": "string", "enum": []string{"BRL"}, "default": "BRL",
	"description": "Moeda (ISO 4217). Pix só liquida em reais: qualquer outra é recusada."}

var argMoneyItems = map[string]any{
	"type":        "array",
	"description": "Itens cobrados.",
	"items": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":      pStr("Nome do item."),
			"quantity":  pNum("Quantidade (inteiro, padrão 1)."),
			"unitPrice": pPixMoney("Preço unitário."),
			"productId": pStr("Produto do catálogo (opcional)."),
		},
		"required": []string{"name", "unitPrice"},
	},
}

// mcpMoney lê um valor monetário do modelo: {amount, currency}, número ou
// texto numérico (aceita vírgula decimal). Devolve amount e a moeda informada
// (maiúscula; "" se não veio).
func mcpMoney(v any, field string) (float64, string, error) {
	switch x := v.(type) {
	case map[string]any:
		amt, _, err := mcpMoney(x["amount"], field+".amount")
		if err != nil {
			return 0, "", err
		}
		cur, _ := x["currency"].(string)
		return amt, strings.ToUpper(strings.TrimSpace(cur)), nil
	case float64:
		return x, "", nil
	case string:
		s := strings.TrimSpace(x)
		if strings.Contains(s, ",") && !strings.Contains(s, ".") {
			s = strings.ReplaceAll(s, ",", ".")
		}
		f, err := strconv.ParseFloat(s, 64)
		if err == nil {
			return f, "", nil
		}
	case nil:
		return 0, "", fmt.Errorf("%s obrigatório", field)
	}
	return 0, "", fmt.Errorf("%s inválido: use {\"amount\": 250.00, \"currency\": \"BRL\"}", field)
}

// mcpMergeCurrency junta as moedas informadas; divergência é erro.
func mcpMergeCurrency(cur *string, got, field string) error {
	if got == "" {
		return nil
	}
	if len(got) != 3 {
		return fmt.Errorf("%s: moeda %q não é um código ISO 4217 (ex.: BRL)", field, got)
	}
	if *cur != "" && *cur != got {
		return fmt.Errorf("moedas diferentes no mesmo pedido (%s e %s)", *cur, got)
	}
	*cur = got
	return nil
}

// mcpProductMoneyIn: price/salePrice {amount, currency} → campos da REST
// (price e salePrice em reais + currency).
func mcpProductMoneyIn(a mcpArgs) error {
	cur := strings.ToUpper(a.str("currency"))
	for _, k := range []string{"price", "salePrice"} {
		v, ok := a[k]
		if !ok || v == nil {
			continue
		}
		amt, c, err := mcpMoney(v, k)
		if err != nil {
			return err
		}
		if amt < 0 {
			return fmt.Errorf("%s não pode ser negativo", k)
		}
		if err := mcpMergeCurrency(&cur, c, k); err != nil {
			return err
		}
		a[k] = amt
	}
	if cur != "" {
		a["currency"] = cur
	}
	return nil
}

// mcpPixMoneyIn: valida a moeda (só BRL) e converte amount e itens.
func mcpPixMoneyIn(a mcpArgs) error {
	cur := strings.ToUpper(a.str("currency"))
	if v, ok := a["amount"]; ok && v != nil {
		amt, c, err := mcpMoney(v, "amount")
		if err != nil {
			return err
		}
		if err := mcpMergeCurrency(&cur, c, "amount"); err != nil {
			return err
		}
		a["amount"] = amt
	}
	if raw, ok := a["items"].([]any); ok {
		out := make([]any, 0, len(raw))
		for i, it := range raw {
			m, ok := it.(map[string]any)
			if !ok {
				return fmt.Errorf("items[%d] deve ser objeto {name, quantity, unitPrice}", i)
			}
			n := map[string]any{}
			for k, v := range m {
				n[k] = v
			}
			pv, has := m["unitPrice"]
			if !has {
				pv, has = m["amount"] // forma antiga: amount em reais
			}
			if !has {
				return fmt.Errorf("items[%d].unitPrice obrigatório", i)
			}
			amt, c, err := mcpMoney(pv, fmt.Sprintf("items[%d].unitPrice", i))
			if err != nil {
				return err
			}
			if err := mcpMergeCurrency(&cur, c, fmt.Sprintf("items[%d]", i)); err != nil {
				return err
			}
			delete(n, "unitPrice")
			n["amount"] = amt
			out = append(out, n)
		}
		a["items"] = out
	}
	if err := pixCurrencyCheck(cur); err != nil {
		return err
	}
	a["currency"] = "BRL"
	return nil
}

// mcpCatalogMoneyOut troca, em qualquer produto da resposta, o preço bruto em
// milésimos por {amount, currency}, guardando o bruto em priceAmount1000.
func mcpCatalogMoneyOut(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = mcpCatalogMoneyOut(x[i])
		}
	case map[string]any:
		for k, e := range x {
			x[k] = mcpCatalogMoneyOut(e)
		}
		cur, hasCur := x["currency"].(string)
		if !hasCur {
			return x
		}
		for _, f := range []struct{ raw, out, keep string }{
			{"price", "price", "priceAmount1000"},
			{"sale_price", "salePrice", "salePriceAmount1000"},
		} {
			rawV, ok := x[f.raw]
			if !ok {
				continue
			}
			n, ok := mcpRaw1000(rawV)
			delete(x, f.raw)
			if !ok {
				x[f.out] = nil
				continue
			}
			x[f.out] = map[string]any{"amount": math.Round(float64(n)/10) / 100, "currency": cur}
			x[f.keep] = n
		}
	}
	return v
}

func mcpRaw1000(v any) (int64, bool) {
	switch x := v.(type) {
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	case float64:
		return int64(x), true
	}
	return 0, false
}

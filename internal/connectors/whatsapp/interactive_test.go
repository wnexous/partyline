package whatsapp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wnexous/partyline/internal/api/dto"
)

// WAM-01: a list menu from a business bot is text that names its title, body, footer and every row
// with its id, under the section it is in.
func TestParseListMenu(t *testing.T) {
	p := parse(t, frame(t, testInstance, groupInfo("MENU1"), `{"listMessage":{
		"title":"Borracharia","description":"Escolha uma opção","buttonText":"Ver opções","footerText":"Atendimento 24h",
		"listType":1,"sections":[
			{"title":"Serviços","rows":[{"title":"Troca de pneu","description":"Aro 13 a 17","rowID":"svc_troca"},{"title":"Alinhamento","rowID":"svc_alin"}]},
			{"title":"Outros","rows":[{"title":"Falar com atendente","rowID":"human"}]}]}}`))
	require.Equal(t, string(dto.MessageKindText), p.Inbound.Kind)
	require.Equal(t, strings.Join([]string{
		"Menu: Borracharia",
		"Escolha uma opção",
		"Atendimento 24h",
		"Options (Ver opções):",
		"Serviços:",
		"- Troca de pneu: Aro 13 a 17 [id: svc_troca]",
		"- Alinhamento [id: svc_alin]",
		"Outros:",
		"- Falar com atendente [id: human]",
	}, "\n"), p.Inbound.Text)
	require.Empty(t, p.UnknownKeys)
}

// WAM-01: a list inside a view-once envelope is read the same way, and a huge list names how many
// options it left out.
func TestParseListMenuBoundedAndWrapped(t *testing.T) {
	rows := make([]string, 0, maxMenuOptions+3)
	for i := range maxMenuOptions + 3 {
		rows = append(rows, `{"title":"opt`+string(rune('a'+i%26))+`","rowID":"r"}`)
	}
	p := parse(t, frame(t, testInstance, groupInfo("MENU2"),
		`{"viewOnceMessage":{"message":{"listMessage":{"title":"Big","sections":[{"rows":[`+strings.Join(rows, ",")+`]}]}}}}`))
	require.Equal(t, string(dto.MessageKindText), p.Inbound.Kind)
	require.True(t, strings.HasPrefix(p.Inbound.Text, "Menu: Big\nOptions:\n- opta [id: r]"))
	require.True(t, strings.HasSuffix(p.Inbound.Text, "\n(and 3 more)"))
}

// WAM-01: buttons, a native flow message (quick replies, a link, a call, a copy code and a single
// select list) and a template with buttons name each option the same way.
func TestParseButtonMenus(t *testing.T) {
	p := parse(t, frame(t, testInstance, groupInfo("BTN1"), `{"buttonsMessage":{"Header":{"Text":"Olá"},
		"contentText":"Como posso ajudar?","footerText":"Bot","headerType":2,
		"buttons":[{"buttonID":"orc","buttonText":{"displayText":"Orçamento"},"type":1},{"buttonID":"end","buttonText":{"displayText":"Endereço"},"type":1}]}}`))
	require.Equal(t, "Buttons: Olá\nComo posso ajudar?\nBot\nOptions:\n- Orçamento [id: orc]\n- Endereço [id: end]", p.Inbound.Text)

	p = parse(t, frame(t, testInstance, groupInfo("BTN2"), `{"interactiveMessage":{"header":{"title":"Loja"},"body":{"text":"Escolha"},
		"footer":{"text":"rodapé"},"InteractiveMessage":{"NativeFlowMessage":{"buttons":[
		{"name":"quick_reply","buttonParamsJSON":"{\"display_text\":\"Sim\",\"id\":\"yes\"}"},
		{"name":"cta_url","buttonParamsJSON":"{\"display_text\":\"Site\",\"url\":\"https://example.com\"}"},
		{"name":"cta_call","buttonParamsJSON":"{\"display_text\":\"Ligar\",\"phone_number\":\"+5511999990000\"}"},
		{"name":"cta_copy","buttonParamsJSON":"{\"display_text\":\"Cupom\",\"copy_code\":\"OFF10\"}"},
		{"name":"single_select","buttonParamsJSON":"{\"title\":\"Ver\",\"sections\":[{\"title\":\"S\",\"rows\":[{\"title\":\"A\",\"description\":\"desc\",\"id\":\"a\"}]}]}"}]}}}}`))
	require.Equal(t, strings.Join([]string{
		"Menu: Loja", "Escolha", "rodapé", "Options (Ver):",
		"- Sim [id: yes]", "- Site: https://example.com", "- Ligar: +5511999990000", "- Cupom: copy OFF10",
		"S:", "- A: desc [id: a]",
	}, "\n"), p.Inbound.Text)

	p = parse(t, frame(t, testInstance, groupInfo("BTN3"), `{"templateMessage":{"hydratedTemplate":{"Title":{"HydratedTitleText":"Pedido"},
		"hydratedContentText":"Confirma?","hydratedButtons":[{"HydratedButton":{"QuickReplyButton":{"displayText":"Confirmar","ID":"ok"}},"index":0},
		{"HydratedButton":{"UrlButton":{"displayText":"Rastrear","URL":"https://example.com/t"}},"index":1}]}}}`))
	require.Equal(t, "Buttons: Pedido\nConfirma?\nOptions:\n- Confirmar [id: ok]\n- Rastrear: https://example.com/t", p.Inbound.Text)
}

// WAM-01: an answer to a menu is the option chosen, with its id.
func TestParseMenuAnswers(t *testing.T) {
	for _, tc := range []struct{ msg, want string }{
		{`{"listResponseMessage":{"title":"Troca de pneu","listType":1,"singleSelectReply":{"selectedRowID":"svc_troca"}}}`, "Chose: Troca de pneu [id: svc_troca]"},
		{`{"buttonsResponseMessage":{"selectedButtonID":"orc","Response":{"SelectedDisplayText":"Orçamento"},"type":1}}`, "Chose: Orçamento [id: orc]"},
		{`{"templateButtonReplyMessage":{"selectedID":"ok","selectedDisplayText":"Confirmar"}}`, "Chose: Confirmar [id: ok]"},
		{`{"interactiveResponseMessage":{"body":{"text":"Sim"},"InteractiveResponseMessage":{"NativeFlowResponseMessage":{"name":"quick_reply","paramsJSON":"{\"id\":\"yes\"}"}}}}`, "Chose: Sim [id: yes]"},
	} {
		p := parse(t, frame(t, testInstance, groupInfo("ANS"), tc.msg))
		require.Equal(t, string(dto.MessageKindText), p.Inbound.Kind)
		require.Equal(t, tc.want, p.Inbound.Text)
	}
}

// WAM-01: a reply that quotes a menu shows the menu in its quote.
func TestQuoteOfAMenu(t *testing.T) {
	p := parse(t, frame(t, testInstance, groupInfo("QM1"), `{"extendedTextMessage":{"text":"a segunda",
		"contextInfo":{"stanzaID":"MENU1","participant":"5511900000000@s.whatsapp.net",
		"quotedMessage":{"listMessage":{"title":"Borracharia","sections":[{"rows":[{"title":"Troca","rowID":"t"}]}]}}}}}`))
	require.NotNil(t, p.Inbound.Quote)
	require.Contains(t, p.Inbound.Quote.Preview, "Menu: Borracharia")
}

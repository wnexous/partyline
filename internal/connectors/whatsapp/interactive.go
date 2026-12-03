package whatsapp

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Interactive messages (WAM-01): business bots send menus (a list, buttons, a template with buttons, a
// native flow message) and people answer them by choosing an option. Partyline delivers a menu as text
// that names every option with the id the bot gave it, so an AI can read the menu and answer with the
// option's title; an answer to a menu is the option chosen.
//
// evolution-go sends the message as the JSON of whatsmeow's Go structs: plain fields under their proto
// names, a oneof under the Go names of the oneof and of its case ("Header": {"Text": "..."}). pick reads
// either spelling.

// maxMenuOptions bounds the options a menu lists, so a huge catalogue stays a readable message.
const maxMenuOptions = 50

// interactiveText is the text of an interactive message, and false when msg is not one.
func interactiveText(msg map[string]json.RawMessage) (string, bool) {
	if node := obj(msg["listMessage"]); node != nil {
		return listText(node), true
	}
	if node := obj(msg["buttonsMessage"]); node != nil {
		return buttonsText(node), true
	}
	if node := obj(msg["interactiveMessage"]); node != nil {
		return nativeFlowText(node), true
	}
	if node := obj(msg["templateMessage"]); node != nil {
		return templateText(node), true
	}
	if node := obj(msg["listResponseMessage"]); node != nil {
		return chosen(str(node["title"]), str(obj(node["singleSelectReply"])["selectedRowID"])), true
	}
	if node := obj(msg["buttonsResponseMessage"]); node != nil {
		text := str(pick(node, "Response", "response")["SelectedDisplayText"])
		if text == "" {
			text = str(node["selectedDisplayText"])
		}
		return chosen(text, str(node["selectedButtonID"])), true
	}
	if node := obj(msg["templateButtonReplyMessage"]); node != nil {
		return chosen(str(node["selectedDisplayText"]), str(node["selectedID"])), true
	}
	if node := obj(msg["interactiveResponseMessage"]); node != nil {
		return interactiveResponseText(node), true
	}
	return "", false
}

// menu builds the text of a menu: its non-empty lines, then the options under their heading.
type menu struct {
	lines   []string
	options []string
	more    int
}

func (m *menu) line(s string) {
	if s = strings.TrimSpace(s); s != "" {
		m.lines = append(m.lines, s)
	}
}

// option adds "- title: detail [id: id]", leaving out what is empty.
func (m *menu) option(title, detail, id string) {
	if len(m.options) >= maxMenuOptions {
		m.more++
		return
	}
	s := "- " + strings.TrimSpace(title)
	if detail = strings.TrimSpace(detail); detail != "" {
		s += ": " + detail
	}
	if id = strings.TrimSpace(id); id != "" {
		s += " [id: " + id + "]"
	}
	m.options = append(m.options, s)
}

// section adds a heading among the options.
func (m *menu) section(title string) {
	if title = strings.TrimSpace(title); title != "" && len(m.options) < maxMenuOptions {
		m.options = append(m.options, title+":")
	}
}

func (m *menu) String(kind, heading string) string {
	head := kind
	if len(m.lines) > 0 {
		head += ": " + m.lines[0]
		m.lines = m.lines[1:]
	}
	out := append([]string{head}, m.lines...)
	if len(m.options) > 0 {
		h := "Options"
		if heading = strings.TrimSpace(heading); heading != "" {
			h += " (" + heading + ")"
		}
		out = append(out, h+":")
		out = append(out, m.options...)
		if m.more > 0 {
			out = append(out, fmt.Sprintf("(and %d more)", m.more))
		}
	}
	return strings.Join(out, "\n")
}

func listText(node map[string]json.RawMessage) string {
	var m menu
	m.line(str(node["title"]))
	m.line(str(node["description"]))
	m.line(str(node["footerText"]))
	for _, raw := range list(node["sections"]) {
		s := obj(raw)
		m.section(str(s["title"]))
		for _, row := range list(s["rows"]) {
			r := obj(row)
			m.option(str(r["title"]), str(r["description"]), first(r, "rowID", "rowId"))
		}
	}
	return m.String("Menu", str(node["buttonText"]))
}

func buttonsText(node map[string]json.RawMessage) string {
	var m menu
	m.line(str(pick(node, "Header", "header")["Text"]))
	m.line(str(node["text"]))
	m.line(str(node["contentText"]))
	m.line(str(node["footerText"]))
	for _, raw := range list(node["buttons"]) {
		b := obj(raw)
		m.option(str(obj(b["buttonText"])["displayText"]), "", first(b, "buttonID", "buttonId"))
	}
	return m.String("Buttons", "")
}

func nativeFlowText(node map[string]json.RawMessage) string {
	var m menu
	m.line(str(obj(node["header"])["title"]))
	m.line(str(obj(node["header"])["subtitle"]))
	m.line(str(obj(node["body"])["text"]))
	m.line(str(obj(node["footer"])["text"]))
	heading := ""
	flow := obj(node["nativeFlowMessage"])
	if flow == nil {
		flow = obj(pick(node, "InteractiveMessage", "interactiveMessage")["NativeFlowMessage"])
	}
	for _, raw := range list(flow["buttons"]) {
		b := obj(raw)
		params := map[string]json.RawMessage{}
		_ = json.Unmarshal([]byte(first(b, "buttonParamsJSON", "buttonParamsJson")), &params)
		label := str(params["display_text"])
		switch str(b["name"]) {
		case "single_select":
			heading = str(params["title"])
			for _, sec := range list(params["sections"]) {
				s := obj(sec)
				m.section(str(s["title"]))
				for _, row := range list(s["rows"]) {
					r := obj(row)
					m.option(str(r["title"]), strings.TrimSpace(str(r["header"])+" "+str(r["description"])), str(r["id"]))
				}
			}
		case "quick_reply":
			m.option(label, "", str(params["id"]))
		case "cta_url":
			m.option(label, str(params["url"]), "")
		case "cta_call":
			m.option(label, str(params["phone_number"]), "")
		case "cta_copy":
			m.option(label, "copy "+str(params["copy_code"]), "")
		default:
			if label == "" {
				label = str(b["name"])
			}
			if label != "" {
				m.option(label, "", str(params["id"]))
			}
		}
	}
	return m.String("Menu", heading)
}

func templateText(node map[string]json.RawMessage) string {
	format := pick(node, "Format", "format")
	if t := obj(format["InteractiveMessageTemplate"]); t != nil {
		return nativeFlowText(t)
	}
	t := obj(node["hydratedTemplate"])
	if t == nil {
		t = obj(format["HydratedFourRowTemplate"])
	}
	var m menu
	m.line(str(pick(t, "Title", "title")["HydratedTitleText"]))
	m.line(str(t["hydratedContentText"]))
	m.line(str(t["hydratedFooterText"]))
	for _, raw := range list(t["hydratedButtons"]) {
		b := pick(obj(raw), "HydratedButton", "hydratedButton")
		switch {
		case obj(b["QuickReplyButton"]) != nil:
			q := obj(b["QuickReplyButton"])
			m.option(str(q["displayText"]), "", first(q, "ID", "id"))
		case obj(b["UrlButton"]) != nil:
			u := obj(b["UrlButton"])
			m.option(str(u["displayText"]), first(u, "URL", "url"), "")
		case obj(b["CallButton"]) != nil:
			c := obj(b["CallButton"])
			m.option(str(c["displayText"]), str(c["phoneNumber"]), "")
		}
	}
	return m.String("Buttons", "")
}

func interactiveResponseText(node map[string]json.RawMessage) string {
	text := str(obj(node["body"])["text"])
	flow := obj(node["nativeFlowResponseMessage"])
	if flow == nil {
		flow = obj(pick(node, "InteractiveResponseMessage", "interactiveResponseMessage")["NativeFlowResponseMessage"])
	}
	params := map[string]json.RawMessage{}
	_ = json.Unmarshal([]byte(first(flow, "paramsJSON", "paramsJson")), &params)
	id := str(params["id"])
	if text == "" {
		text = str(params["title"])
	}
	return chosen(text, id)
}

// chosen is the text of an answer to a menu: "Chose: title [id: id]".
func chosen(title, id string) string {
	s := "Chose: " + strings.TrimSpace(title)
	if id = strings.TrimSpace(id); id != "" {
		s += " [id: " + id + "]"
	}
	return s
}

// pick is the first of the named fields of node that holds an object.
func pick(node map[string]json.RawMessage, names ...string) map[string]json.RawMessage {
	for _, n := range names {
		if o := obj(node[n]); o != nil {
			return o
		}
	}
	return nil
}

// first is the first of the named string fields of node that is not empty.
func first(node map[string]json.RawMessage, names ...string) string {
	for _, n := range names {
		if s := str(node[n]); s != "" {
			return s
		}
	}
	return ""
}

func list(raw json.RawMessage) []json.RawMessage {
	var out []json.RawMessage
	_ = json.Unmarshal(raw, &out)
	return out
}

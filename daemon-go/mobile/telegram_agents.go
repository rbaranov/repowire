package mobile

// Agents is an adapter-local navigation flow. A selection never sends to an
// agent; only a reply bound to a verified compose prompt can do that.
import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

const agentMarker = "✍ Пишем сессии: "

// agentMarkerOld marks drafts sent before the texts here became Russian: a
// late reply to one is still refused, not routed as an ordinary message.
const agentMarkerOld = "✍ Repowire compose · "
const agentPickerHead = "Кому написать? Нажми номер."
const agentTTL = 15 * time.Minute

// A page is a message, limited by Telegram to 4096 characters: 20 rows with
// the caps in agentPage stay under it.
const agentPageSize = 20
const agentButtonsPerRow = 6
const agentPickerCap = 32
const agentPromptCap = 64

type agentTarget struct {
	id, machine, address, label, name, status, backend string
	// section is where the person filed the session in its runtime's own UI
	// ("" for none); sectionOrder is that section's place among the others.
	section      string
	sectionOrder int
	// place is how the machine reads in the chat (machineName); "" reads by
	// the machine's id.
	place string
}

// where is the machine as a row names it.
func (t agentTarget) where() string {
	if t.place != "" {
		return t.place
	}
	return agentMachine(t.machine)
}

type agentPicker struct {
	creation      string
	user, message int64
	targets       []agentTarget
	partial       bool
	expires       time.Time
	busy          bool
	closed        bool
}
type agentPrompt struct {
	creation       string
	user, message  int64
	target         agentTarget
	expires        time.Time
	state          string // ready, inflight, unknown, accepted, rejected, cancelled
	update, source int64
	body, failure  string
}
type telegramAgents struct {
	identifying chan struct{}
	mu          sync.Mutex
	botID       int64
	pickers     map[string]*agentPicker
	prompts     map[int64]*agentPrompt
	creating    int
	nextUnknown int64
}

func tgID(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		if n > -9007199254740992 && n < 9007199254740992 && n == float64(int64(n)) {
			return int64(n)
		}
	}
	return 0
}
func agentUser(m map[string]any) int64 {
	if m["sender_chat"] != nil {
		return 0
	}
	from, _ := m["from"].(map[string]any)
	if from["is_bot"] == true {
		return 0
	}
	return tgID(from["id"])
}
func agentContext(m map[string]any) bool {
	return m["message_thread_id"] == nil && m["is_topic_message"] != true && m["business_connection_id"] == nil && m["external_reply"] == nil
}
func agentsCommand(s string) bool {
	if peersKey(s) {
		return true
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return false
	}
	switch strings.ToLower(words[0]) {
	case "/agents", "/peers", "/list":
		return true
	}
	return false
}
func (a *telegramAgents) prune(now time.Time) {
	for k, p := range a.pickers {
		if !p.busy && now.After(p.expires) {
			delete(a.pickers, k)
		}
	}
	for k, p := range a.prompts {
		if p.state != "inflight" && now.After(p.expires) {
			delete(a.prompts, k)
		}
	}
}
func (b *Telegram) ownAgentBot(ctx context.Context) (int64, error) {
	a := &b.agents
	a.mu.Lock()
	if a.botID > 0 {
		id := a.botID
		a.mu.Unlock()
		return id, nil
	}
	if pending := a.identifying; pending != nil {
		a.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		a.mu.Lock()
		id := a.botID
		a.mu.Unlock()
		if id == 0 {
			return 0, fmt.Errorf("could not verify compose bot identity")
		}
		return id, nil
	}
	pending := make(chan struct{})
	a.identifying = pending
	a.mu.Unlock()
	var me struct {
		ID  int64 `json:"id"`
		Bot bool  `json:"is_bot"`
	}
	err := b.call(ctx, "getMe", map[string]any{}, &me)
	if err == nil && (me.ID <= 0 || !me.Bot) {
		err = fmt.Errorf("could not verify compose bot identity")
	}
	a.mu.Lock()
	if err == nil {
		a.botID = me.ID
	}
	a.identifying = nil
	close(pending)
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return me.ID, nil
}
func (b *Telegram) agentRoster(ctx context.Context, activeOnly bool) ([]agentTarget, bool, error) {
	path := "/peers?machines=all&listed=true&addressable=true"
	// Only the presentation read applies an online/busy filter below.
	// Both reads delegate listed eligibility (including parent liveness) to the daemon.
	var out struct {
		Peers      []map[string]any `json:"peers"`
		Self       string           `json:"self"`
		Partial    []string         `json:"partial"`
		RelayError string           `json:"relay_error"`
	}
	resp, err := b.daemon.JSON(ctx, http.MethodGet, path, nil, &out)
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode != 200 {
		return nil, false, fmt.Errorf("agent roster unavailable")
	}
	var targets []agentTarget
	for _, p := range out.Peers {
		role := textField(p, "role")
		if role != "agent" && role != "orchestrator" {
			continue
		}
		if p["addressable"] == false || textField(p, "initiator") == "system" {
			continue
		}
		id := textField(p, "peer_id")
		if id == "" || id == b.daemon.PeerID() {
			continue
		}
		status := textField(p, "status")
		if activeOnly && status != "online" && status != "busy" {
			continue
		}
		machine := textField(p, "machine")
		unreadable := false
		for _, failed := range out.Partial {
			if machine == failed {
				unreadable = true
			}
		}
		if unreadable || (out.RelayError != "" && machine != "" && machine != out.Self) {
			continue
		}
		address := textField(p, "address")
		// With no relay self identity, /peers supplies only this daemon's local
		// rows. Remote rows must have their server-supplied canonical address.
		if len(address) > 512 || len(id) > 256 || len(machine) > 128 {
			continue
		}
		if address == "" {
			if machine != "" && machine != out.Self {
				continue
			}
			address = id
		}
		target := agentTarget{id: id, machine: machine, address: address, label: agentTitle(p, machine), name: textField(p, "display_name"), status: status, backend: textField(p, "backend"), place: b.machineName(machine)}
		if section, ok := p["section"].(map[string]any); ok {
			target.section = textField(section, "name")
			if order, ok := section["order"].(float64); ok {
				target.sectionOrder = int(order)
			}
		}
		targets = append(targets, target)
	}
	// Filed sessions first, section by section in the person's own order;
	// the rest after them.
	sort.Slice(targets, func(i, j int) bool {
		x, y := targets[i], targets[j]
		if (x.section == "") != (y.section == "") {
			return x.section != ""
		}
		if x.sectionOrder != y.sectionOrder {
			return x.sectionOrder < y.sectionOrder
		}
		return x.section+"\x00"+x.label+"\x00"+x.machine+"\x00"+x.address < y.section+"\x00"+y.label+"\x00"+y.machine+"\x00"+y.address
	})
	return targets, len(out.Partial) > 0 || out.RelayError != "", nil
}
func (b *Telegram) verifyAgent(ctx context.Context, t agentTarget) error {
	rows, _, err := b.agentRoster(ctx, false)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.id == t.id && r.machine == t.machine && r.address == t.address {
			if r.label != t.label || r.name != t.name {
				return fmt.Errorf("agent label changed; choose it again")
			}
			return nil
		}
	}
	return fmt.Errorf("destination unavailable or changed; choose it again")
}
func shortAgent(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}
func agentMachine(s string) string {
	if s == "" {
		return "этот мак"
	}
	return strings.TrimSuffix(s, ".local")
}

// machineName is how a machine reads in the chat: its label from
// telegram.machine_labels, else its id without ".local".
func (b *Telegram) machineName(machine string) string {
	if label := b.machineLabels[machine]; label != "" {
		return label
	}
	return agentMachine(machine)
}

// agentTitle is the session's own title. The daemon's label is made for a
// whole roster: it names the machine of a remote agent, and gives the address
// when any other session, even one long closed, had the same title. Here the
// machine is told apart by agentPage, and so are two listed twins.
func agentTitle(p map[string]any, machine string) string {
	if metadata, ok := p["metadata"].(map[string]any); ok {
		if title := proto.TitleLabel(textField(metadata, "native_name")); title != "" {
			return title
		}
	}
	label := senderLabel(textField(p, "label"), textField(p, "display_name"), nil)
	if machine != "" {
		label = strings.TrimSuffix(strings.TrimSuffix(label, " on "+machine), "@"+machine)
	}
	return label
}

// agentRuntimes are the runtimes a row names; Claude Code, the usual one, is not.
var agentRuntimes = map[string]string{"claude-code": "", "codex": "Codex", "opencode": "OpenCode", "pi": "Pi"}

func agentRuntime(backend string) string {
	if name, known := agentRuntimes[backend]; known {
		return name
	}
	return backend
}

// agentPage puts the titles into the message and only numbers on the buttons:
// a Telegram button is one line cut in the middle, so titles there could not
// be read. The machine is named only when the roster has more than one.
func agentPage(token string, p *agentPicker, page int) (string, any) {
	pages := (len(p.targets) + agentPageSize - 1) / agentPageSize
	start := page * agentPageSize
	end := min(start+agentPageSize, len(p.targets))
	machines, titles, sections, busy := map[string]bool{}, map[string]int{}, false, false
	for _, t := range p.targets {
		machines[t.machine] = true
		titles[t.label]++
		sections = sections || t.section != ""
		busy = busy || t.status == "busy"
	}
	var text strings.Builder
	text.WriteString(agentPickerHead)
	if pages > 1 {
		fmt.Fprintf(&text, " Страница %d из %d.", page+1, pages)
	}
	if busy {
		text.WriteString(" ⏳ – сейчас работает.")
	}
	rows := [][]map[string]string{}
	for i := start; i < end; i++ {
		t := p.targets[i]
		if i == start || t.section != p.targets[i-1].section {
			text.WriteString("\n")
			if sections {
				section := t.section
				if section == "" {
					section = "Без группы"
				}
				text.WriteString("\n<b>" + html.EscapeString(shortAgent(section, 32)) + "</b>")
			}
		}
		fmt.Fprintf(&text, "\n%d. %s", i+1, html.EscapeString(shortAgent(t.label, 80)))
		if titles[t.label] > 1 {
			text.WriteString(" [" + html.EscapeString(shortAgent(t.name, 28)) + "]")
		}
		if runtime := agentRuntime(t.backend); runtime != "" {
			text.WriteString(" · " + html.EscapeString(shortAgent(runtime, 12)))
		}
		if len(machines) > 1 {
			text.WriteString(" (" + html.EscapeString(shortAgent(t.where(), 20)) + ")")
		}
		if t.status == "busy" {
			text.WriteString(" ⏳")
		}
		if (i-start)%agentButtonsPerRow == 0 {
			rows = append(rows, nil)
		}
		rows[len(rows)-1] = append(rows[len(rows)-1], map[string]string{"text": strconv.Itoa(i + 1), "callback_data": fmt.Sprintf("ag:%s:s:%d", token, i)})
	}
	nav := []map[string]string{}
	if page > 0 {
		nav = append(nav, map[string]string{"text": "‹ Назад", "callback_data": fmt.Sprintf("ag:%s:p:%d", token, page-1)})
	}
	if page+1 < pages {
		nav = append(nav, map[string]string{"text": "Дальше ›", "callback_data": fmt.Sprintf("ag:%s:p:%d", token, page+1)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []map[string]string{{"text": "Обновить", "callback_data": "ag:" + token + ":r:0"}, {"text": "Закрыть", "callback_data": "ag:" + token + ":x:0"}})
	if p.partial {
		text.WriteString("\n\nЧасть маков не ответила, их сессий здесь нет.")
	}
	return text.String(), map[string]any{"inline_keyboard": rows}
}
func (b *Telegram) openAgents(ctx context.Context, m map[string]any, creation string) error {
	user := agentUser(m)
	if user <= 0 || !agentContext(m) {
		return b.send(ctx, "Agent picker requires an identified user in an ordinary chat (not a topic or business message).", nil)
	}
	if _, err := b.ownAgentBot(ctx); err != nil {
		_ = b.send(ctx, "Could not verify this bot. No compose draft was opened.", nil)
		return err
	}
	targets, partial, err := b.agentRoster(ctx, true)
	if err != nil {
		return b.send(ctx, "✗ Couldn't list agents. Try Agents again.", nil)
	}
	if len(targets) == 0 {
		return b.send(ctx, "No agents online.", nil)
	}
	var entropy [12]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(entropy[:])
	p := &agentPicker{creation: creation, user: user, targets: targets, partial: partial, expires: time.Now().Add(agentTTL), busy: true}
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	if a.pickers == nil {
		a.pickers = map[string]*agentPicker{}
	}
	for _, previous := range a.pickers {
		if previous.creation == creation {
			a.mu.Unlock()
			return nil
		}
	}
	if len(a.pickers) >= agentPickerCap {
		a.mu.Unlock()
		return b.send(ctx, "Too many recent agent pickers; wait for an existing picker receipt to expire.", nil)
	}
	a.pickers[token] = p
	a.mu.Unlock()
	text, markup := agentPage(token, p, 0)
	var sent struct {
		ID int64 `json:"message_id"`
	}
	err = b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": text, "parse_mode": "HTML", "reply_markup": markup}, &sent)
	a.mu.Lock()
	p.message = sent.ID
	p.busy = false
	a.mu.Unlock()
	if err != nil || sent.ID <= 0 {
		// Creation is terminal for this update even if the response was lost.
		// Failure of this best-effort notice must not replay the creation.
		_ = b.send(ctx, "The picker could not be confirmed. Tap Agents again to retry deliberately.", nil)
		return nil
	}
	return nil
}
func (b *Telegram) agentCallback(ctx context.Context, c, m map[string]any) error {
	refuse := func() error { return b.send(ctx, "This agent picker is unavailable. Tap Agents again.", nil) }
	parts := strings.Split(textField(c, "data"), ":")
	if len(parts) != 4 || len(textField(c, "data")) > 64 || textField(c, "id") == "" || len(textField(c, "id")) > 256 || !agentContext(m) {
		return refuse()
	}
	user := agentUser(c)
	botID, identityErr := b.ownAgentBot(ctx)
	from, _ := m["from"].(map[string]any)
	if identityErr != nil {
		return b.send(ctx, "Could not verify this bot. No draft was opened. Tap Agents again.", nil)
	}
	if tgID(from["id"]) != botID || from["is_bot"] != true {
		return refuse()
	}
	if user <= 0 {
		return refuse()
	}
	i, err := strconv.Atoi(parts[3])
	if err != nil || i < 0 {
		return refuse()
	}
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	p := a.pickers[parts[1]]
	if p == nil || p.busy || p.closed || p.user != user || p.message != tgID(m["message_id"]) || time.Now().After(p.expires) {
		a.mu.Unlock()
		return refuse()
	}
	p.busy = true
	snapshot := *p
	a.mu.Unlock()
	defer func() { a.mu.Lock(); p.busy = false; a.mu.Unlock() }()
	switch parts[2] {
	case "x":
		a.mu.Lock()
		p.closed = true
		a.mu.Unlock()
		return b.call(ctx, "editMessageText", map[string]any{"chat_id": b.chatID, "message_id": p.message, "text": "Список закрыт.", "reply_markup": map[string]any{"inline_keyboard": []any{}}}, nil)
	case "r":
		a.mu.Lock()
		p.closed = true
		a.mu.Unlock()
		return b.openAgents(ctx, map[string]any{"from": c["from"]}, "c:"+textField(c, "id"))
	case "p":
		if i >= (len(snapshot.targets)+agentPageSize-1)/agentPageSize {
			return refuse()
		}
		text, markup := agentPage(parts[1], &snapshot, i)
		return b.call(ctx, "editMessageText", map[string]any{"chat_id": b.chatID, "message_id": p.message, "text": text, "parse_mode": "HTML", "reply_markup": markup}, nil)
	case "s":
		if i >= len(snapshot.targets) {
			return refuse()
		}
		t := snapshot.targets[i]
		if err := b.verifyAgent(ctx, t); err != nil {
			return b.send(ctx, "✗ "+err.Error(), nil)
		}
		a.mu.Lock()
		a.prune(time.Now())
		for _, previous := range a.prompts {
			if previous.creation == "c:"+textField(c, "id") {
				a.mu.Unlock()
				return nil
			}
		}
		if len(a.prompts)+a.creating >= agentPromptCap {
			a.mu.Unlock()
			return b.send(ctx, "Too many compose drafts; wait for an existing draft to expire.", nil)
		}
		a.creating++
		a.mu.Unlock()
		text := agentMarker + shortAgent(t.label, 100) + "\nОтветь на это сообщение, и текст уйдёт ей. Отменить: /cancel. Черновик ждёт 15 минут.\n\nМак: " + shortAgent(agentMachine(t.machine), 64) + "\nАдрес: " + t.address
		var sent struct {
			ID int64 `json:"message_id"`
		}
		err := b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": text, "reply_markup": map[string]any{"force_reply": true, "input_field_placeholder": "Сообщение: " + shortAgent(t.label, 45)}, "reply_parameters": map[string]any{"message_id": tgID(m["message_id"])}}, &sent)
		a.mu.Lock()
		// Ambiguous creation remains a reserved slot until TTL; there is no
		// safe returned prompt ID. A marker reply will fail closed regardless.
		if a.prompts == nil {
			a.prompts = map[int64]*agentPrompt{}
		}
		if err == nil && sent.ID > 0 {
			a.creating--
			a.prompts[sent.ID] = &agentPrompt{creation: "c:" + textField(c, "id"), user: user, message: sent.ID, target: t, expires: time.Now().Add(agentTTL), state: "ready"}
		} else { // bounded reservation with an unaddressable private key
			a.creating--
			a.nextUnknown--
			key := a.nextUnknown
			a.prompts[key] = &agentPrompt{creation: "c:" + textField(c, "id"), expires: time.Now().Add(agentTTL), state: "unknown"}
		}
		a.mu.Unlock()
		if err != nil || sent.ID <= 0 {
			_ = b.send(ctx, "The compose prompt could not be confirmed. No agent message was sent. Choose again deliberately.", nil)
			return nil
		}
		return nil
	}
	return refuse()
}

// This classifier precedes photo upload, forwards, inbox replies and plain
// answers. Marker text can only deny an expired draft, never select a target.
func (b *Telegram) agentMessage(ctx context.Context, u, m map[string]any) (bool, error) {
	parent, _ := m["reply_to_message"].(map[string]any)
	id := tgID(parent["message_id"])
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	p := a.prompts[id]
	a.mu.Unlock()
	quoted := textField(parent, "text")
	marker := strings.HasPrefix(quoted, agentMarker) || strings.HasPrefix(quoted, agentMarkerOld)
	if p == nil && !marker {
		if parent == nil && agentsCommand(strings.TrimSpace(textField(m, "text"))) {
			return true, b.openAgents(ctx, m, fmt.Sprintf("m:%d:%d", tgID(u["update_id"]), tgID(m["message_id"])))
		}
		return false, nil
	}
	deny := func(s string) (bool, error) { return true, b.send(ctx, s, nil) }
	botID, err := b.ownAgentBot(ctx)
	if err != nil {
		_ = b.send(ctx, "Could not verify this compose reply. No message was sent.", nil)
		return true, err
	}
	from, _ := parent["from"].(map[string]any)
	if !b.matchesChat(parent) || !agentContext(m) || !agentContext(parent) || tgID(from["id"]) != botID || from["is_bot"] != true || agentUser(m) <= 0 {
		return deny("Cannot verify this compose reply. Tap Agents again.")
	}
	if p == nil {
		return deny("This compose draft expired or the bridge restarted. Tap Agents again; an earlier send may have an unknown outcome.")
	}
	body := strings.TrimSpace(textField(m, "text"))
	update, source := tgID(u["update_id"]), tgID(m["message_id"])
	a.mu.Lock()
	if a.prompts[id] != p || p.user != agentUser(m) || p.message != id || time.Now().After(p.expires) {
		a.mu.Unlock()
		return deny("This compose draft is unavailable for this user. Tap Agents again.")
	}
	if p.state == "inflight" {
		a.mu.Unlock()
		return deny("This draft already has a send in progress. Wait for its result.")
	}
	same := p.update == update && p.source == source && p.body == body
	if p.state == "cancelled" {
		a.mu.Unlock()
		return deny("This compose draft was cancelled. Tap Agents to start another.")
	}
	if p.state == "accepted" {
		a.mu.Unlock()
		return deny("This draft was already sent. Tap Agents to start another.")
	}
	if p.state == "unknown" && !same {
		a.mu.Unlock()
		return deny("The previous send's outcome is unknown. This draft cannot send a different message.")
	}
	if p.state == "rejected" && same {
		failure := p.failure
		a.mu.Unlock()
		return deny("✗ " + failure)
	}
	if p.state != "unknown" && body == "/cancel" {
		p.state = "cancelled"
		a.mu.Unlock()
		return deny("Compose draft cancelled.")
	}
	// Unsupported media with a text field is rejected too; no upload occurs.
	if m["photo"] != nil || m["document"] != nil || m["video"] != nil || m["audio"] != nil || m["voice"] != nil || m["sticker"] != nil {
		a.mu.Unlock()
		return deny("Compose drafts accept text only. No attachment was sent.")
	}
	if body == "" || source <= 0 || update <= 0 || strings.HasPrefix(body, "/") || strings.HasPrefix(body, "@") {
		a.mu.Unlock()
		return deny("Reply with plain text only, or /cancel. Use a new ordinary message for commands or @addressing.")
	}
	wasUnknown := p.state == "unknown"
	p.state = "inflight"
	p.update = update
	p.source = source
	p.body = body
	a.mu.Unlock()
	if err := b.verifyAgent(ctx, p.target); err != nil {
		a.mu.Lock()
		if wasUnknown {
			p.state = "unknown"
		} else {
			p.state = "rejected"
		}
		p.failure = err.Error()
		a.mu.Unlock()
		return deny("✗ " + err.Error())
	}
	ref := strconv.FormatInt(source, 10)
	failure, item, sendErr := chatSend(ctx, b.daemon, "telegram", ref, ref, map[string]any{"to": p.target.address, "text": body})
	a.mu.Lock()
	if sendErr != nil {
		p.state = "unknown"
	} else if failure != "" {
		p.state = "rejected"
		p.failure = failure
	} else {
		p.state = "accepted"
	}
	a.mu.Unlock()
	if sendErr != nil {
		return true, sendErr
	}
	if failure != "" {
		return deny("✗ " + failure)
	}
	_ = b.react(ctx, source, reactionSent)
	b.noteSent(ctx, item, source)
	return true, nil
}

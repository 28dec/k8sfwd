package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type forwardStatus int

const (
	statusIdle forwardStatus = iota
	statusConnecting
	statusActive
	statusError
	statusUnsupported
)

func (s forwardStatus) glyph() string {
	switch s {
	case statusActive:
		return activeGlyphStyle.Render("●")
	case statusConnecting:
		return connectingGlyphStyle.Render("◌")
	case statusError:
		return errorGlyphStyle.Render("✗")
	case statusUnsupported:
		return errorGlyphStyle.Render("⚠")
	default:
		return idleGlyphStyle.Render("○")
	}
}

func (s forwardStatus) label() string {
	switch s {
	case statusActive:
		return "active"
	case statusConnecting:
		return "connect"
	case statusError:
		return "error"
	case statusUnsupported:
		return "unsupp"
	default:
		return "idle"
	}
}

// servicePort is one exposed port of a service.
type servicePort struct {
	Port int32
	Name string // optional port name from the service spec
}

// serviceEntry is one service in the forward list; it renders as one row
// per port, with the service cell merged (shown on the first row only).
type serviceEntry struct {
	Name        string
	Namespace   string
	Kind        string // resolution kind: Selector or Slice (EndpointSlice)
	Ports       []servicePort
	Status      forwardStatus
	ConnectedAt time.Time // zero when not active
	LocalIP     string    // assigned loopback IP, empty when not active
	RetryCount  int       // consecutive failed attempts, reset when ready
}

// rowRef maps a visible list row back to its service entry and port.
type rowRef struct {
	entryIndex int
	portIndex  int
}

// rows flattens entries into one row per service port. Cursor and
// scrolling operate on these rows; toggling acts on the whole service.
func (m mainModel) rows() []rowRef {
	var refs []rowRef
	for entryIndex, entry := range m.entries {
		portCount := len(entry.Ports)
		if portCount == 0 {
			portCount = 1 // defensive: a service with no ports still gets a row
		}
		for portIndex := 0; portIndex < portCount; portIndex++ {
			refs = append(refs, rowRef{entryIndex: entryIndex, portIndex: portIndex})
		}
	}
	return refs
}

var (
	headerStyle          = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Background(lipgloss.Color("236")).Padding(0, 1)
	headerAccentStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214")).Background(lipgloss.Color("236"))
	panelBorderStyle     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240")).Padding(1, 2)
	tableHeaderStyle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("245"))
	logTimeStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	footerStyle          = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	footerKeyStyle       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	activeGlyphStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("82"))
	connectingGlyphStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	errorGlyphStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	idleGlyphStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	dimTextStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
)

const maxLogLines = 200

type mainModel struct {
	kubeconfigPath string
	connection     *clusterConnection
	connectError   string

	forwardEvents chan forwardEventMsg
	forwards      *forwardController
	// wantForwarded tracks user intent per service: a forward that dies
	// while wanted gets reconnected; a user-stopped one stays down
	wantForwarded map[string]bool

	entries     []serviceEntry
	cursorIndex int
	pendingG    bool // first 'g' of a 'gg' jump

	logLines []string

	searchOpen bool
	search     searchModel

	firstForwardAt time.Time // header uptime starts at first active forward
	windowWidth    int
	windowHeight   int

	loadingSpinner spinner.Model
}

func newLoadingSpinner() spinner.Model {
	return spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(headerAccentStyle))
}

// --- messages ---

type clusterConnectedMsg struct {
	connection *clusterConnection
	err        error
}

type clusterProbedMsg struct {
	serviceCount   int
	namespaceCount int
	err            error
}

type clockTickMsg time.Time

func newMainModel(kubeconfigPath string) mainModel {
	return mainModel{
		kubeconfigPath: kubeconfigPath,
		forwardEvents:  make(chan forwardEventMsg, 64),
		wantForwarded:  map[string]bool{},
		loadingSpinner: newLoadingSpinner(),
	}
}

func (m mainModel) Init() tea.Cmd {
	return tea.Batch(connectCmd(m.kubeconfigPath), clockTickCmd(), listenForwardEventsCmd(m.forwardEvents), m.loadingSpinner.Tick)
}

// connectionPending reports whether we're still waiting for the cluster.
func (m mainModel) connectionPending() bool {
	return m.connection == nil && m.connectError == ""
}

// listenForwardEventsCmd pumps one event from the forward goroutines into
// the bubbletea loop; re-armed after every received event.
func listenForwardEventsCmd(events chan forwardEventMsg) tea.Cmd {
	return func() tea.Msg { return <-events }
}

func connectCmd(kubeconfigPath string) tea.Cmd {
	return func() tea.Msg {
		connection, err := connectToCluster(kubeconfigPath)
		return clusterConnectedMsg{connection: connection, err: err}
	}
}

func probeCmd(connection *clusterConnection) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		serviceCount, namespaceCount, err := connection.countServices(ctx)
		return clusterProbedMsg{serviceCount: serviceCount, namespaceCount: namespaceCount, err: err}
	}
}

func clockTickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return clockTickMsg(t) })
}

func (m *mainModel) appendLog(format string, args ...any) {
	line := logTimeStyle.Render(time.Now().Format("15:04:05")) + " " + fmt.Sprintf(format, args...)
	m.logLines = append(m.logLines, line)
	if len(m.logLines) > maxLogLines {
		m.logLines = m.logLines[len(m.logLines)-maxLogLines:]
	}
}

// sortEntries keeps active forwards on top, then everything else,
// alphabetical by namespace/name inside each group.
func (m *mainModel) sortEntries() {
	sort.SliceStable(m.entries, func(i, j int) bool {
		iActive := m.entries[i].Status == statusActive || m.entries[i].Status == statusConnecting
		jActive := m.entries[j].Status == statusActive || m.entries[j].Status == statusConnecting
		if iActive != jActive {
			return iActive
		}
		if m.entries[i].Namespace != m.entries[j].Namespace {
			return m.entries[i].Namespace < m.entries[j].Namespace
		}
		return m.entries[i].Name < m.entries[j].Name
	})
}

func (m mainModel) Update(msg tea.Msg) (mainModel, tea.Cmd) {
	// popup-related messages are handled here regardless of focus
	switch msg := msg.(type) {
	case servicesPickedMsg:
		m.searchOpen = false
		added := 0
		for _, cand := range msg.picked {
			if m.hasEntry(cand.Service.Namespace, cand.Service.Name) {
				continue
			}
			var ports []servicePort
			for _, p := range cand.Service.Spec.Ports {
				ports = append(ports, servicePort{Port: p.Port, Name: p.Name})
			}
			m.entries = append(m.entries, serviceEntry{
				Name:      cand.Service.Name,
				Namespace: cand.Service.Namespace,
				Kind:      cand.Kind,
				Ports:     ports,
				Status:    statusIdle,
			})
			added++
		}
		m.sortEntries()
		m.persistEntries()
		m.appendLog("added %d service(s) from search (%d already in list)", added, len(msg.picked)-added)
		return m, nil
	case searchCancelledMsg:
		m.searchOpen = false
		return m, nil
	case searchDataLoadedMsg:
		var cmd tea.Cmd
		m.search, cmd = m.search.Update(msg)
		return m, cmd
	}

	// while the popup is open it owns the keyboard
	if m.searchOpen {
		if key, ok := msg.(tea.KeyMsg); ok {
			var cmd tea.Cmd
			m.search, cmd = m.search.Update(key)
			return m, cmd
		}
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.windowWidth, m.windowHeight = msg.Width, msg.Height
		var cmd tea.Cmd
		m.search, cmd = m.search.Update(msg)
		return m, cmd

	case clusterConnectedMsg:
		if msg.err != nil {
			m.connectError = msg.err.Error()
			m.appendLog("connection failed: %v", msg.err)
			return m, nil
		}
		m.connection = msg.connection
		m.forwards = newForwardController(m.connection, m.forwardEvents)
		m.appendLog("connected: context %q, cluster %q", m.connection.ContextName, m.connection.ClusterName)
		m.restoreSavedServices()
		return m, probeCmd(m.connection)

	case spinner.TickMsg:
		// only animate while something is actually loading
		if m.connectionPending() || (m.searchOpen && m.search.stage == stageLoading) {
			var cmd tea.Cmd
			m.loadingSpinner, cmd = m.loadingSpinner.Update(msg)
			if m.searchOpen {
				m.search.loadingSpinner = m.loadingSpinner
			}
			return m, cmd
		}
		return m, nil

	case forwardEventMsg:
		retryCmd := m.applyForwardEvent(msg)
		return m, tea.Batch(retryCmd, listenForwardEventsCmd(m.forwardEvents))

	case retryForwardMsg:
		for i := range m.entries {
			entry := &m.entries[i]
			if serviceKeyOf(entry.Namespace, entry.Name) != msg.serviceKey {
				continue
			}
			if m.forwards != nil && m.wantForwarded[msg.serviceKey] && entry.Status == statusConnecting {
				m.appendLog("reconnecting %s (attempt %d)", msg.serviceKey, entry.RetryCount)
				m.forwards.Start(entry.Namespace, entry.Name)
			}
			break
		}
		return m, nil

	case clusterProbedMsg:
		if msg.err != nil {
			m.appendLog("listing services failed: %v", msg.err)
			return m, nil
		}
		m.appendLog("cluster reachable: %d services across %d namespaces — press / to pick services", msg.serviceCount, msg.namespaceCount)
		return m, nil

	case clockTickMsg:
		return m, clockTickCmd()

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m mainModel) handleKey(msg tea.KeyMsg) (mainModel, tea.Cmd) {
	key := msg.String()
	if key != "g" {
		m.pendingG = false
	}
	switch key {
	case "Q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		if m.cursorIndex < len(m.rows())-1 {
			m.cursorIndex++
		}
	case "k", "up":
		if m.cursorIndex > 0 {
			m.cursorIndex--
		}
	case "g":
		if m.pendingG {
			m.cursorIndex = 0
			m.pendingG = false
		} else {
			m.pendingG = true
		}
	case "G":
		if rowCount := len(m.rows()); rowCount > 0 {
			m.cursorIndex = rowCount - 1
		}
	case " ", "enter":
		visibleRows := m.rows()
		if len(visibleRows) == 0 {
			m.appendLog("nothing to toggle — list is empty, press / to add services")
			break
		}
		if m.forwards == nil {
			m.appendLog("not connected yet — cannot forward")
			break
		}
		entry := &m.entries[visibleRows[m.cursorIndex].entryIndex]
		m.toggleEntry(entry)
		m.sortEntries()
	case "D":
		visibleRows := m.rows()
		if len(visibleRows) == 0 {
			break
		}
		entryIndex := visibleRows[m.cursorIndex].entryIndex
		entry := m.entries[entryIndex]
		if entry.Status == statusActive || entry.Status == statusConnecting {
			m.appendLog("refusing to delete %s/%s while forwarding — stop it first (space/enter)", entry.Namespace, entry.Name)
			break
		}
		m.entries = append(m.entries[:entryIndex], m.entries[entryIndex+1:]...)
		delete(m.wantForwarded, serviceKeyOf(entry.Namespace, entry.Name))
		if m.cursorIndex >= len(m.rows()) && m.cursorIndex > 0 {
			m.cursorIndex = len(m.rows()) - 1
		}
		m.persistEntries()
		m.appendLog("deleted %s/%s from list", entry.Namespace, entry.Name)
	case "A":
		if m.forwards == nil || len(m.entries) == 0 {
			break
		}
		// if anything is idle, forward everything; otherwise unforward everything
		anyIdle := false
		for _, e := range m.entries {
			if e.Status == statusIdle || e.Status == statusError {
				anyIdle = true
				break
			}
		}
		for i := range m.entries {
			entry := &m.entries[i]
			if anyIdle && (entry.Status == statusIdle || entry.Status == statusError) {
				m.startEntry(entry)
			} else if !anyIdle && (entry.Status == statusActive || entry.Status == statusConnecting) {
				m.stopEntry(entry)
			}
		}
		if anyIdle {
			m.appendLog("forwarding ALL services")
		} else {
			m.appendLog("unforwarding ALL services")
		}
		m.sortEntries()
	case "/":
		if m.connection == nil {
			m.appendLog("not connected to a cluster yet — cannot search")
			break
		}
		m.searchOpen = true
		m.search = newSearchModel(m.windowWidth, m.windowHeight)
		m.search.loadingSpinner = m.loadingSpinner
		return m, tea.Batch(loadSearchDataCmd(m.connection), m.loadingSpinner.Tick)
	}
	return m, nil
}

func (m *mainModel) toggleEntry(entry *serviceEntry) {
	switch entry.Status {
	case statusIdle, statusError, statusUnsupported:
		m.startEntry(entry)
	case statusActive, statusConnecting:
		m.stopEntry(entry)
	}
}

func (m *mainModel) startEntry(entry *serviceEntry) {
	entry.Status = statusConnecting
	entry.RetryCount = 0
	m.wantForwarded[serviceKeyOf(entry.Namespace, entry.Name)] = true
	m.appendLog("starting forward %s/%s ...", entry.Namespace, entry.Name)
	m.forwards.Start(entry.Namespace, entry.Name)
}

func (m *mainModel) stopEntry(entry *serviceEntry) {
	m.wantForwarded[serviceKeyOf(entry.Namespace, entry.Name)] = false
	m.appendLog("stopping forward %s/%s", entry.Namespace, entry.Name)
	m.forwards.Stop(serviceKeyOf(entry.Namespace, entry.Name))
}

// retryForwardMsg fires after a backoff delay to re-attempt a wanted forward.
type retryForwardMsg struct{ serviceKey string }

// retryBackoff: 1s, 2s, 4s, ... capped at 30s.
func retryBackoff(retryCount int) time.Duration {
	delay := time.Second << uint(retryCount)
	if delay > 30*time.Second || delay <= 0 {
		delay = 30 * time.Second
	}
	return delay
}

// applyForwardEvent maps goroutine events onto list entries; returns a
// delayed retry command when a wanted forward died.
func (m *mainModel) applyForwardEvent(event forwardEventMsg) tea.Cmd {
	var entry *serviceEntry
	for i := range m.entries {
		if serviceKeyOf(m.entries[i].Namespace, m.entries[i].Name) == event.serviceKey {
			entry = &m.entries[i]
			break
		}
	}
	if entry == nil {
		return nil
	}
	// error details can be URL-laden essays; the log panel is not a pager
	if len(event.detail) > 160 {
		event.detail = event.detail[:159] + "…"
	}
	var retryCmd tea.Cmd
	switch event.kind {
	case forwardEventReady:
		entry.Status = statusActive
		entry.ConnectedAt = time.Now()
		entry.LocalIP = event.localIP
		entry.RetryCount = 0
		if m.firstForwardAt.IsZero() {
			m.firstForwardAt = time.Now()
		}
		m.appendLog("● %s active on %s (%s)", event.serviceKey, event.localIP, event.detail)
	case forwardEventStopped:
		entry.Status = statusIdle
		entry.ConnectedAt = time.Time{}
		entry.LocalIP = ""
		m.appendLog("○ %s stopped", event.serviceKey)
	case forwardEventFailed:
		entry.ConnectedAt = time.Time{}
		entry.LocalIP = ""
		if m.wantForwarded[event.serviceKey] {
			// still wanted: keep it visually "connecting" and retry with backoff
			entry.Status = statusConnecting
			delay := retryBackoff(entry.RetryCount)
			entry.RetryCount++
			m.appendLog("✗ %s dropped: %s — retrying in %s", event.serviceKey, event.detail, delay)
			key := event.serviceKey
			retryCmd = tea.Tick(delay, func(time.Time) tea.Msg { return retryForwardMsg{serviceKey: key} })
		} else {
			entry.Status = statusError
			m.appendLog("✗ %s failed: %s", event.serviceKey, event.detail)
		}
	case forwardEventUnsupported:
		entry.Status = statusUnsupported
		m.wantForwarded[event.serviceKey] = false // pointless to retry
		m.appendLog("⚠ %s unsupported: %s", event.serviceKey, event.detail)
	case forwardEventInfo:
		m.appendLog("%s: %s", event.serviceKey, event.detail)
	}
	m.sortEntries()
	return retryCmd
}

// restoreSavedServices pre-fills the list from state.json (as idle —
// forwards never auto-start on launch).
func (m *mainModel) restoreSavedServices() {
	saved := loadAppState().SavedServices[m.kubeconfigPath]
	for _, s := range saved {
		if m.hasEntry(s.Namespace, s.Name) {
			continue
		}
		m.entries = append(m.entries, serviceEntry{
			Name:      s.Name,
			Namespace: s.Namespace,
			Kind:      s.Kind,
			Ports:     s.Ports,
			Status:    statusIdle,
		})
	}
	if len(saved) > 0 {
		m.sortEntries()
		m.appendLog("restored %d saved service(s) from previous sessions", len(saved))
	}
}

func (m *mainModel) persistEntries() {
	saved := make([]SavedService, 0, len(m.entries))
	for _, e := range m.entries {
		saved = append(saved, SavedService{Namespace: e.Namespace, Name: e.Name, Kind: e.Kind, Ports: e.Ports})
	}
	if err := persistServiceList(m.kubeconfigPath, saved); err != nil {
		m.appendLog("saving service list failed: %v", err)
	}
}

func (m mainModel) hasEntry(namespace, name string) bool {
	for _, e := range m.entries {
		if e.Namespace == namespace && e.Name == name {
			return true
		}
	}
	return false
}

// --- view ---

func (m mainModel) View() string {
	if m.windowWidth == 0 {
		return "loading..."
	}
	if m.searchOpen {
		return m.search.View()
	}
	header := m.renderHeader()
	footer := m.renderFooter()

	remainingHeight := m.windowHeight - lipgloss.Height(header) - lipgloss.Height(footer)
	if remainingHeight < 6 {
		remainingHeight = 6
	}
	// borders eat 2 rows per panel; split leftover ~55/45 between list and log
	listInnerHeight := remainingHeight*55/100 - 2
	logInnerHeight := remainingHeight - (listInnerHeight + 2) - 2
	if listInnerHeight < 1 {
		listInnerHeight = 1
	}
	if logInnerHeight < 1 {
		logInnerHeight = 1
	}

	// panel padding (1 row top/bottom) eats 2 of each panel's inner height
	listPanel := panelBorderStyle.Width(m.windowWidth - 2).Height(listInnerHeight).Render(m.renderServiceList(listInnerHeight - 2))
	logPanel := panelBorderStyle.Width(m.windowWidth - 2).Height(logInnerHeight).Render(m.renderLogPanel(logInnerHeight - 2))

	return lipgloss.JoinVertical(lipgloss.Left, header, listPanel, logPanel, footer)
}

const asciiLogo = `▌ ▄▖  ▐▘    ▌
▙▘▙▌▛▘▜▘▌▌▌▛▌
▛▖▙▌▄▌▐ ▚▚▘▙▌`

func (m mainModel) renderHeader() string {
	uptime := "--:--:--"
	if !m.firstForwardAt.IsZero() {
		uptime = time.Since(m.firstForwardAt).Round(time.Second).String()
	}
	contextPart := "connecting..."
	if m.connectError != "" {
		contextPart = errorGlyphStyle.Render("connection failed")
	} else if m.connection != nil {
		contextPart = fmt.Sprintf("context: %s  cluster: %s", headerAccentStyle.Render(m.connection.ContextName), headerAccentStyle.Render(m.connection.ClusterName))
	}

	var totalServices, totalActive, totalFailed, totalConnecting int
	for _, e := range m.entries {
		totalServices += len(e.Ports)
		for range e.Ports {
			switch e.Status {
			case statusActive:
				totalActive++
			case statusError:
				totalFailed++
			case statusConnecting:
				totalConnecting++
			}
		}
	}

	line1 := "kubeconfig: " + headerAccentStyle.Render(m.kubeconfigPath) + "   " + contextPart
	line2 := fmt.Sprintf("services: %s  active: %s  failed: %s  connecting: %s   uptime: %s",
		headerAccentStyle.Render(fmt.Sprintf("%d", totalServices)),
		headerAccentStyle.Render(fmt.Sprintf("%d", totalActive)),
		headerAccentStyle.Render(fmt.Sprintf("%d", totalFailed)),
		headerAccentStyle.Render(fmt.Sprintf("%d", totalConnecting)),
		headerAccentStyle.Render(uptime))
	line3 := dimTextStyle.Background(lipgloss.Color("236")).Render("k8sfwd v1.1.0")

	details := strings.Join([]string{line1, line2, line3}, "\n")
	logo := headerAccentStyle.Render(asciiLogo)
	logoWidth := lipgloss.Width(asciiLogo)
	detailsWidth := m.windowWidth - logoWidth - 4
	if detailsWidth < 0 {
		detailsWidth = 0
	}
	detailsBlock := lipgloss.NewStyle().Width(detailsWidth).Render(details)
	header := lipgloss.JoinHorizontal(lipgloss.Top, detailsBlock, logo)
	return headerStyle.Width(m.windowWidth).Render(header)
}

func (m mainModel) renderServiceList(innerHeight int) string {
	if m.connectionPending() {
		loading := m.loadingSpinner.View() + " connecting to cluster..."
		return lipgloss.Place(m.windowWidth-2, innerHeight, lipgloss.Center, lipgloss.Center, loading)
	}
	rowRefs := m.rows()
	if len(rowRefs) == 0 {
		empty := dimTextStyle.Render("no services yet — press / to search and add services to forward")
		return lipgloss.Place(m.windowWidth-2, innerHeight, lipgloss.Center, lipgloss.Center, empty)
	}

	// responsive widths: STATUS/KIND/TIME are fixed; SERVICE, NAMESPACE and
	// CONNECT split whatever the terminal offers (~35/20/45)
	// 2 chars for > < indicators, 2 glyph, 8 status, 10 kind, 12 time, 4 gaps
	flexible := m.windowWidth - 6 - 2 - 2 - 8 - 10 - 12 - 4
	nameWidth := flexible * 35 / 100
	if nameWidth < 20 {
		nameWidth = 20
	}
	nsWidth := flexible * 20 / 100
	if nsWidth < 12 {
		nsWidth = 12
	}
	connectWidth := flexible - nameWidth - nsWidth
	if connectWidth < 30 {
		connectWidth = 30
	}

	var lines []string
	lines = append(lines, tableHeaderStyle.Render(fmt.Sprintf("  %-*s %-*s %s %-8s %-10s %-12s", nameWidth, "SERVICE", nsWidth, "NAMESPACE", " ", "STATUS", "KIND", "TIME")+fmt.Sprintf("%-*s", connectWidth, "CONNECT")))
	lines = append(lines, "")

	maxVisible := innerHeight - 2 // column header + blank spacer
	if maxVisible < 1 {
		maxVisible = 1
	}
	firstVisible := 0
	if m.cursorIndex >= maxVisible {
		firstVisible = m.cursorIndex - maxVisible + 1
	}
	for i := firstVisible; i < len(rowRefs) && i < firstVisible+maxVisible; i++ {
		ref := rowRefs[i]
		entry := m.entries[ref.entryIndex]

		nameCell := truncateCell(entry.Name, nameWidth-2)
		nsCell := truncateCell(entry.Namespace, nsWidth-2)
		timeCell := "-"
		if !entry.ConnectedAt.IsZero() {
			timeCell = time.Since(entry.ConnectedAt).Round(time.Second).String()
		}
		connectCell := "-"
		if len(entry.Ports) > 0 {
			port := entry.Ports[ref.portIndex]
			connectCell = fmt.Sprintf("%s.%s:%d", entry.Name, entry.Namespace, port.Port)
			if port.Name != "" {
				connectCell += " (" + port.Name + ")"
			}
			connectCell = truncateCell(connectCell, connectWidth-2)
		}

		coloredName := serviceColorStyle(entry.Namespace + "/" + entry.Name).Render(fmt.Sprintf("%-*s", nameWidth, nameCell))
		row := coloredName + fmt.Sprintf(" %-*s %s %-8s %-10s %-12s %s", nsWidth, nsCell, entry.Status.glyph(), entry.Status.label(), entry.Kind, timeCell, connectCell)
		if i == m.cursorIndex {
			rowWidth := ansi.StringWidth(">" + row)
			pad := m.windowWidth - 6 - rowWidth - 1 // -6 border/padding, -1 for trailing <
			if pad < 1 {
				pad = 1
			}
			lines = append(lines, ">"+row+strings.Repeat(" ", pad)+"<")
		} else {
			lines = append(lines, " "+row)
		}
	}
	return strings.Join(lines, "\n")
}

// truncateCell keeps table columns from overflowing into their neighbors.
func truncateCell(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return s[:max-1] + "…"
}

// serviceColorPalette holds readable colors for hash-coloring service names.
// Reds and greens are excluded so name colors never read as status.
var serviceColorPalette = []string{"33", "39", "45", "51", "81", "117", "141", "147", "177", "213", "228", "223"}

// serviceColorStyle returns a stable color per service so all rows of one
// service are instantly recognizable as a group.
func serviceColorStyle(key string) lipgloss.Style {
	hash := uint32(2166136261) // FNV-1a
	for i := 0; i < len(key); i++ {
		hash ^= uint32(key[i])
		hash *= 16777619
	}
	color := serviceColorPalette[hash%uint32(len(serviceColorPalette))]
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color))
}


func (m mainModel) renderLogPanel(innerHeight int) string {
	start := 0
	if len(m.logLines) > innerHeight {
		start = len(m.logLines) - innerHeight
	}
	// clip every line to the panel width: a wrapped line would add visual
	// rows the layout didn't budget for and push the panels apart
	maxLineWidth := m.windowWidth - 8
	if maxLineWidth < 20 {
		maxLineWidth = 20
	}
	clipped := make([]string, 0, len(m.logLines)-start)
	for _, line := range m.logLines[start:] {
		// ansi.Truncate is escape-sequence-aware — plain slicing could cut
		// a color code in half and bleed styles across the screen
		clipped = append(clipped, ansi.Truncate(line, maxLineWidth, "…"))
	}
	return strings.Join(clipped, "\n")
}

func (m mainModel) renderFooter() string {
	hints := []struct{ key, action string }{
		{"j/k", "move up/down"},
		{"space/enter", "toggle forward"},
		{"A", "forward/unforward all"},
		{"D", "delete from list"},
		{"/", "search services"},
		{"Q", "quit"},
	}
	var parts []string
	for _, h := range hints {
		parts = append(parts, footerKeyStyle.Render(h.key)+" "+footerStyle.Render(h.action))
	}
	line := strings.Join(parts, footerStyle.Render("   ·   "))
	return lipgloss.PlaceHorizontal(m.windowWidth, lipgloss.Center, line)
}

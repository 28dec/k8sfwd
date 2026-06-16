package main

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The search popup has two stages: pick a namespace first ("all" supported),
// then fuzzy-search services by keyword. Deliberately NO vim navigation in
// here — every printable key goes into the text input; arrows move the
// highlight, space/enter toggles selection, TAB jumps to the DONE button.

type searchStage int

const (
	stageLoading searchStage = iota
	stageNamespace
	stageKeyword
)

const allNamespacesLabel = "all"

// candidateService is one selectable service in the popup.
type candidateService struct {
	Service  corev1.Service
	Kind     string // "Selector" or "Slice" (no selector → resolved via EndpointSlice)
	Selected bool
}

type searchModel struct {
	stage           searchStage
	loadError       string
	namespaces      []string
	services        []candidateService // all services, every namespace
	chosenNamespace string

	filterInput       textinput.Model
	filteredIndexes   []int // indexes into namespaces (stage 1) or services (stage 2)
	highlightIndex    int   // position within filteredIndexes
	doneButtonFocused bool

	windowWidth  int
	windowHeight int

	loadingSpinner spinner.Model
}

// servicesPickedMsg carries the user's selections back to the main screen.
type servicesPickedMsg struct{ picked []candidateService }

// searchCancelledMsg closes the popup with no changes.
type searchCancelledMsg struct{}

// searchDataLoadedMsg delivers the namespace + service lists fetched on open.
type searchDataLoadedMsg struct {
	namespaces []string
	services   []candidateService
	err        error
}

func newSearchModel(width, height int) searchModel {
	filterInput := textinput.New()
	filterInput.Placeholder = "type to filter namespaces"
	filterInput.CharLimit = 128
	filterInput.Width = 40
	filterInput.Focus()
	return searchModel{stage: stageLoading, filterInput: filterInput, windowWidth: width, windowHeight: height}
}

func loadSearchDataCmd(connection *clusterConnection) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		serviceList, err := connection.Clientset.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
		if err != nil {
			return searchDataLoadedMsg{err: err}
		}
		namespaceSet := map[string]bool{}
		var services []candidateService
		for _, svc := range serviceList.Items {
			namespaceSet[svc.Namespace] = true
			kind := "Selector"
			if len(svc.Spec.Selector) == 0 {
				kind = "Slice"
			}
			services = append(services, candidateService{Service: svc, Kind: kind})
		}
		namespaces := []string{allNamespacesLabel}
		for ns := range namespaceSet {
			namespaces = append(namespaces, ns)
		}
		sort.Strings(namespaces[1:])
		sort.Slice(services, func(i, j int) bool {
			if services[i].Service.Namespace != services[j].Service.Namespace {
				return services[i].Service.Namespace < services[j].Service.Namespace
			}
			return services[i].Service.Name < services[j].Service.Name
		})
		return searchDataLoadedMsg{namespaces: namespaces, services: services}
	}
}

// fuzzyMatch reports whether every rune of keyword appears in candidate
// in order (classic subsequence match), case-insensitive. KISS on purpose.
func fuzzyMatch(keyword, candidate string) bool {
	keyword = strings.ToLower(keyword)
	candidate = strings.ToLower(candidate)
	pos := 0
	for _, r := range keyword {
		idx := strings.IndexRune(candidate[pos:], r)
		if idx < 0 {
			return false
		}
		pos += idx + 1
	}
	return true
}

func (m *searchModel) refilter() {
	keyword := m.filterInput.Value()
	m.filteredIndexes = m.filteredIndexes[:0]
	switch m.stage {
	case stageNamespace:
		for i, ns := range m.namespaces {
			if fuzzyMatch(keyword, ns) {
				m.filteredIndexes = append(m.filteredIndexes, i)
			}
		}
	case stageKeyword:
		for i, cand := range m.services {
			if m.chosenNamespace != allNamespacesLabel && cand.Service.Namespace != m.chosenNamespace {
				continue
			}
			if fuzzyMatch(keyword, cand.Service.Namespace+"/"+cand.Service.Name) {
				m.filteredIndexes = append(m.filteredIndexes, i)
			}
		}
	}
	if m.highlightIndex >= len(m.filteredIndexes) {
		m.highlightIndex = 0
	}
}

func (m searchModel) selectedCount() int {
	count := 0
	for _, cand := range m.services {
		if cand.Selected {
			count++
		}
	}
	return count
}

func (m searchModel) Update(msg tea.Msg) (searchModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.windowWidth, m.windowHeight = msg.Width, msg.Height
		return m, nil

	case searchDataLoadedMsg:
		if msg.err != nil {
			m.loadError = msg.err.Error()
			return m, nil
		}
		m.namespaces = msg.namespaces
		m.services = msg.services
		m.stage = stageNamespace
		m.refilter()
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m searchModel) handleKey(msg tea.KeyMsg) (searchModel, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		return m, func() tea.Msg { return searchCancelledMsg{} }
	}
	if m.stage == stageLoading {
		return m, nil
	}

	switch msg.String() {
	case "up":
		if m.highlightIndex > 0 {
			m.highlightIndex--
		}
		return m, nil
	case "down":
		if m.highlightIndex < len(m.filteredIndexes)-1 {
			m.highlightIndex++
		}
		return m, nil
	case "tab":
		if m.stage == stageKeyword {
			m.doneButtonFocused = !m.doneButtonFocused
		}
		return m, nil
	case " ", "enter":
		return m.handleSelect(msg.String())
	}

	// everything else is typing — feed the filter input
	m.doneButtonFocused = false
	var cmd tea.Cmd
	m.filterInput, cmd = m.filterInput.Update(msg)
	m.refilter()
	return m, cmd
}

func (m searchModel) handleSelect(key string) (searchModel, tea.Cmd) {
	if m.stage == stageNamespace {
		if key == " " {
			// space is ambiguous while picking a namespace; require enter
			return m, nil
		}
		if len(m.filteredIndexes) == 0 {
			return m, nil
		}
		m.chosenNamespace = m.namespaces[m.filteredIndexes[m.highlightIndex]]
		m.stage = stageKeyword
		m.filterInput.SetValue("")
		m.filterInput.Placeholder = "type to fuzzy-search services"
		m.highlightIndex = 0
		m.refilter()
		return m, nil
	}

	// keyword stage
	if m.doneButtonFocused {
		var picked []candidateService
		for _, cand := range m.services {
			if cand.Selected {
				picked = append(picked, cand)
			}
		}
		return m, func() tea.Msg { return servicesPickedMsg{picked: picked} }
	}
	if len(m.filteredIndexes) > 0 {
		idx := m.filteredIndexes[m.highlightIndex]
		m.services[idx].Selected = !m.services[idx].Selected
	}
	return m, nil
}

// --- view ---

var (
	popupBorderStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("214")).Padding(1, 2)
	popupTitleStyle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	popupHighlightStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("214"))
	popupCheckedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("82"))
	doneFocusedStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("214")).Padding(0, 2)
	doneBlurredStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Padding(0, 2)
)

func (m searchModel) View() string {
	popupWidth := m.windowWidth * 70 / 100
	if popupWidth < 50 {
		popupWidth = 50
	}
	if popupWidth > 110 {
		popupWidth = 110
	}
	maxListRows := m.windowHeight - 14
	if maxListRows < 5 {
		maxListRows = 5
	}

	var body strings.Builder
	switch m.stage {
	case stageLoading:
		body.WriteString(popupTitleStyle.Render("search services"))
		body.WriteString("\n\n")
		if m.loadError != "" {
			body.WriteString(welcomeErrorStyle.Render("load failed: " + m.loadError))
		} else {
			body.WriteString(m.loadingSpinner.View() + " loading namespaces and services...")
		}

	case stageNamespace:
		body.WriteString(popupTitleStyle.Render("search services — step 1/2: pick a namespace"))
		body.WriteString("\n\n")
		body.WriteString(m.filterInput.View())
		body.WriteString("\n\n")
		body.WriteString(m.renderRows(maxListRows, popupWidth, func(idx int) string { return m.namespaces[idx] }, nil))

	case stageKeyword:
		body.WriteString(popupTitleStyle.Render("search services — step 2/2: namespace: " + m.chosenNamespace))
		body.WriteString("\n\n")
		body.WriteString(m.filterInput.View())
		body.WriteString("\n\n")
		body.WriteString(m.renderRows(maxListRows, popupWidth,
			func(idx int) string {
				cand := m.services[idx]
				return cand.Service.Namespace + "/" + cand.Service.Name + "  (" + cand.Kind + ")"
			},
			func(idx int) bool { return m.services[idx].Selected }))
		body.WriteString("\n\n")
		doneLabel := "DONE"
		if n := m.selectedCount(); n > 0 {
			doneLabel = doneLabel + " (" + strconv.Itoa(n) + " selected)"
		}
		if m.doneButtonFocused {
			body.WriteString(doneFocusedStyle.Render(doneLabel))
		} else {
			body.WriteString(doneBlurredStyle.Render("[ " + doneLabel + " ]"))
		}
	}

	body.WriteString("\n\n")
	body.WriteString(dimTextStyle.Render(m.footerHint()))

	popup := popupBorderStyle.Width(popupWidth).Render(body.String())
	return lipgloss.Place(m.windowWidth, m.windowHeight, lipgloss.Center, lipgloss.Center, popup)
}

func (m searchModel) footerHint() string {
	switch m.stage {
	case stageNamespace:
		return "type to filter · arrows move · enter pick namespace · esc cancel"
	case stageKeyword:
		return "type to search · arrows move · space/enter select · tab jump to DONE · esc cancel"
	}
	return "esc cancel"
}

func (m searchModel) renderRows(maxRows, popupWidth int, label func(int) string, checked func(int) bool) string {
	if len(m.filteredIndexes) == 0 {
		return dimTextStyle.Render("  no matches")
	}
	firstVisible := 0
	if m.highlightIndex >= maxRows {
		firstVisible = m.highlightIndex - maxRows + 1
	}
	var rows []string
	for pos := firstVisible; pos < len(m.filteredIndexes) && pos < firstVisible+maxRows; pos++ {
		idx := m.filteredIndexes[pos]
		check := ""
		if checked != nil {
			if checked(idx) {
				check = "[x] "
			} else {
				check = "[ ] "
			}
		}
		line := check + label(idx)
		if pos == m.highlightIndex && !m.doneButtonFocused {
			// full-row highlight, plain text under one background
			rows = append(rows, popupHighlightStyle.Width(popupWidth-6).Render("> "+line))
		} else if checked != nil && checked(idx) {
			rows = append(rows, popupCheckedStyle.Render("  "+line))
		} else {
			rows = append(rows, "  "+line)
		}
	}
	if remaining := len(m.filteredIndexes) - (firstVisible + maxRows); remaining > 0 {
		rows = append(rows, dimTextStyle.Render("  ... "+strconv.Itoa(remaining)+" more, keep typing to narrow"))
	}
	return strings.Join(rows, "\n")
}

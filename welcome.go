package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	welcomeTitleStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	welcomeBoxStyle     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(2, 4)
	selectedItemStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color("214"))
	unselectedItemStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("248"))
	welcomeErrorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	welcomeFooterStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	addButtonLabel      = "[ ADD KUBECONFIG ]"
)

// welcomeModel is the kubeconfig picker screen. The cursor walks the
// discovered kubeconfig list plus a trailing ADD KUBECONFIG button.
// Selecting ADD switches to a text input asking for a file path.
type welcomeModel struct {
	state           AppState
	kubeconfigPaths []string
	cursorIndex     int // 0..len(paths)-1 = files, len(paths) = ADD button
	addingNewPath   bool
	pathInput       textinput.Model
	errorMessage    string
	windowWidth     int
	windowHeight    int
}

func newWelcomeModel() welcomeModel {
	state := loadAppState()
	paths := discoverKubeconfigPaths(state)

	pathInput := textinput.New()
	pathInput.Placeholder = "/path/to/kubeconfig.yaml"
	pathInput.CharLimit = 512
	pathInput.Width = 50

	cursorIndex := 0
	for i, p := range paths {
		if p == state.LastUsedKubeconfig {
			cursorIndex = i
			break
		}
	}

	return welcomeModel{
		state:           state,
		kubeconfigPaths: paths,
		cursorIndex:     cursorIndex,
		pathInput:       pathInput,
	}
}

// kubeconfigChosenMsg tells the root model to leave the welcome screen.
type kubeconfigChosenMsg struct{ path string }

func (m welcomeModel) Init() tea.Cmd { return nil }

func (m welcomeModel) Update(msg tea.Msg) (welcomeModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.windowWidth, m.windowHeight = msg.Width, msg.Height
		return m, nil
	case tea.KeyMsg:
		if m.addingNewPath {
			return m.updatePathInput(msg)
		}
		return m.updatePicker(msg)
	}
	return m, nil
}

func (m welcomeModel) updatePicker(msg tea.KeyMsg) (welcomeModel, tea.Cmd) {
	addButtonIndex := len(m.kubeconfigPaths)
	switch msg.String() {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "j", "down":
		if m.cursorIndex < addButtonIndex {
			m.cursorIndex++
		}
	case "k", "up":
		if m.cursorIndex > 0 {
			m.cursorIndex--
		}
	case "g":
		m.cursorIndex = 0
	case "G":
		m.cursorIndex = addButtonIndex
	case "enter", " ":
		if m.cursorIndex == addButtonIndex {
			m.addingNewPath = true
			m.errorMessage = ""
			m.pathInput.SetValue("")
			m.pathInput.Focus()
			return m, textinput.Blink
		}
		chosen := m.kubeconfigPaths[m.cursorIndex]
		m.state.LastUsedKubeconfig = chosen
		if err := saveAppState(m.state); err != nil {
			m.errorMessage = "failed to save state: " + err.Error()
			return m, nil
		}
		return m, func() tea.Msg { return kubeconfigChosenMsg{path: chosen} }
	}
	return m, nil
}

func (m welcomeModel) updatePathInput(msg tea.KeyMsg) (welcomeModel, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc":
		m.addingNewPath = false
		m.errorMessage = ""
		return m, nil
	case "enter":
		rawPath := strings.TrimSpace(m.pathInput.Value())
		if strings.HasPrefix(rawPath, "~/") {
			homeDir, _ := os.UserHomeDir()
			rawPath = filepath.Join(homeDir, rawPath[2:])
		}
		info, err := os.Stat(rawPath)
		if err != nil || info.IsDir() {
			m.errorMessage = "not a readable file: " + rawPath
			return m, nil
		}
		m.state.AddedKubeconfigPaths = append(m.state.AddedKubeconfigPaths, rawPath)
		if err := saveAppState(m.state); err != nil {
			m.errorMessage = "failed to save state: " + err.Error()
			return m, nil
		}
		m.kubeconfigPaths = discoverKubeconfigPaths(m.state)
		m.addingNewPath = false
		m.errorMessage = ""
		for i, p := range m.kubeconfigPaths {
			if p == rawPath {
				m.cursorIndex = i
			}
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.pathInput, cmd = m.pathInput.Update(msg)
	return m, cmd
}

func (m welcomeModel) View() string {
	// box width tracks the terminal: 60%, clamped to [50, 100] columns
	boxContentWidth := 60
	if m.windowWidth > 0 {
		boxContentWidth = m.windowWidth * 60 / 100
		if boxContentWidth < 50 {
			boxContentWidth = 50
		}
		if boxContentWidth > 100 {
			boxContentWidth = 100
		}
	}
	centered := lipgloss.NewStyle().Width(boxContentWidth).Align(lipgloss.Center)

	renderEntry := func(text string, selected bool) string {
		if selected {
			return centered.Render(selectedItemStyle.Render(" > " + text + " < "))
		}
		return centered.Render(unselectedItemStyle.Render(text))
	}

	var body strings.Builder
	body.WriteString(centered.Render(welcomeTitleStyle.Render("k8sfwd — kubeconfig picker")))
	body.WriteString("\n\n")

	if m.addingNewPath {
		body.WriteString(centered.Render("path to kubeconfig:"))
		body.WriteString("\n\n")
		body.WriteString(centered.Render(m.pathInput.View()))
		body.WriteString("\n")
	} else {
		for i, path := range m.kubeconfigPaths {
			body.WriteString(renderEntry(path, i == m.cursorIndex) + "\n")
		}
		body.WriteString("\n")
		body.WriteString(renderEntry(addButtonLabel, m.cursorIndex == len(m.kubeconfigPaths)))
		body.WriteString("\n")
	}

	if m.errorMessage != "" {
		body.WriteString("\n" + centered.Render(welcomeErrorStyle.Render(m.errorMessage)) + "\n")
	}

	box := welcomeBoxStyle.Render(body.String())
	footer := welcomeFooterStyle.Render("j/k move · enter/space select · q quit")
	if m.addingNewPath {
		footer = welcomeFooterStyle.Render("enter confirm · esc cancel")
	}
	content := lipgloss.JoinVertical(lipgloss.Center, box, "", footer)

	if m.windowWidth == 0 {
		return content
	}
	return lipgloss.Place(m.windowWidth, m.windowHeight, lipgloss.Center, lipgloss.Center, content)
}

func renderWelcomeFatal(err error) string {
	return fmt.Sprintf("k8sfwd: %v\n", err)
}

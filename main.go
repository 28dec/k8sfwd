package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/go-logr/logr"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/klog/v2"
)

// silenceKubernetesLogging stops client-go/klog from writing to stderr —
// a TUI owns the terminal, and stray writes shred the alt screen. Forward
// failures still reach the log panel via the event channel.
func silenceKubernetesLogging() {
	klog.SetLogger(logr.Discard())
	utilruntime.ErrorHandlers = []utilruntime.ErrorHandler{
		func(_ context.Context, _ error, _ string, _ ...interface{}) {},
	}
}

type screen int

const (
	screenWelcome screen = iota
	screenMain
)

// rootModel owns which screen is visible and routes messages to it.
type rootModel struct {
	currentScreen     screen
	welcome           welcomeModel
	main              mainModel
	chosenKubeconfig  string
	lastWindowSizeMsg tea.WindowSizeMsg
}

func newRootModel() rootModel {
	return rootModel{currentScreen: screenWelcome, welcome: newWelcomeModel()}
}

func (m rootModel) Init() tea.Cmd { return m.welcome.Init() }

func (m rootModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		m.lastWindowSizeMsg = size
	}
	switch msg := msg.(type) {
	case kubeconfigChosenMsg:
		m.chosenKubeconfig = msg.path
		m.currentScreen = screenMain
		m.main = newMainModel(msg.path)
		// replay the last known window size so the main screen lays out immediately
		var sizeCmd tea.Cmd
		m.main, sizeCmd = m.main.Update(m.lastWindowSizeMsg)
		return m, tea.Batch(m.main.Init(), sizeCmd)
	}
	switch m.currentScreen {
	case screenWelcome:
		var cmd tea.Cmd
		m.welcome, cmd = m.welcome.Update(msg)
		return m, cmd
	case screenMain:
		var cmd tea.Cmd
		m.main, cmd = m.main.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m rootModel) View() string {
	switch m.currentScreen {
	case screenWelcome:
		return m.welcome.View()
	case screenMain:
		return m.main.View()
	}
	return ""
}

// cleanupSystemState undoes everything k8sfwd put on this machine:
// tagged /etc/hosts lines and lo0 aliases — including strays from a
// previous crashed run. Safe to call multiple times.
func cleanupSystemState() {
	_ = globalHosts.PurgeAll()
	globalLoopback.ReleaseAll()
	sweepStrayLoopbackAliases()
}

// runCleanupCommand is the manual escape hatch: `sudo k8sfwd cleanup`.
func runCleanupCommand() {
	if err := globalHosts.PurgeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "k8sfwd cleanup: %s: %v\n", hostsFilePath, err)
		os.Exit(1)
	}
	fmt.Printf("removed all '%s' lines from %s\n", hostsTagPrefix, hostsFilePath)
	if removed := sweepStrayLoopbackAliases(); len(removed) > 0 {
		fmt.Printf("removed lo0 aliases: %v\n", removed)
	} else {
		fmt.Println("no stray lo0 aliases found")
	}
}

func main() {
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "k8sfwd needs root to edit /etc/hosts and add loopback aliases.")
		fmt.Fprintln(os.Stderr, "run: sudo k8sfwd")
		os.Exit(1)
	}

	if len(os.Args) > 1 && os.Args[1] == "cleanup" {
		runCleanupCommand()
		return
	}

	// purge leftovers a previous crashed run may have left behind
	if err := globalHosts.PurgeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "k8sfwd: cleaning %s: %v\n", hostsFilePath, err)
		os.Exit(1)
	}
	sweepStrayLoopbackAliases()
	defer cleanupSystemState()

	silenceKubernetesLogging()
	program := tea.NewProgram(newRootModel(), tea.WithAltScreen())

	signalCh := make(chan os.Signal, 1)
	signal.Notify(signalCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-signalCh
		program.Quit()
	}()

	if _, err := program.Run(); err != nil {
		cleanupSystemState()
		fmt.Fprint(os.Stderr, renderWelcomeFatal(err))
		os.Exit(1)
	}
}

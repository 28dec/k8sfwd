package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/go-logr/logr"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/klog/v2"
)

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

func cleanupSystemState() {
	_ = globalHosts.PurgeAll()
	globalLoopback.ReleaseAll()
	if _, err := platformSweepStrayAliases(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not sweep stray loopback aliases: %v\n", err)
	}
}

func runCleanupCommand() {
	if err := globalHosts.PurgeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "k8sfwd cleanup: %s: %v\n", hostsFilePath, err)
		os.Exit(1)
	}
	fmt.Printf("removed all '%s' lines from %s\n", hostsTagPrefix, hostsFilePath)
	removed, err := platformSweepStrayAliases()
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nWARNING: could not sweep loopback aliases: %v\n", err)
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "to clean up manually:")
		fmt.Fprintln(os.Stderr, "  1. find your loopback interface index:")
		fmt.Fprintln(os.Stderr, "       netsh interface ipv4 show interfaces")
		fmt.Fprintln(os.Stderr, "  2. list addresses on it (replace <IDX> with the index):")
		fmt.Fprintln(os.Stderr, "       netsh interface ipv4 show ipaddresses interface=<IDX>")
		fmt.Fprintln(os.Stderr, "  3. delete each 127.1.* address:")
		fmt.Fprintln(os.Stderr, "       netsh interface ipv4 delete address interface=<IDX> address=<IP>")
		os.Exit(1)
	}
	if len(removed) > 0 {
		fmt.Printf("removed loopback aliases: %v\n", removed)
	} else {
		fmt.Println("no stray loopback aliases found")
	}
}

func main() {
	if err := checkPrivilege(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if len(os.Args) > 1 && os.Args[1] == "cleanup" {
		runCleanupCommand()
		return
	}

	if err := globalHosts.PurgeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "k8sfwd: cleaning %s: %v\n", hostsFilePath, err)
		os.Exit(1)
	}
	if _, err := platformSweepStrayAliases(); err != nil {
		fmt.Fprintf(os.Stderr, "k8sfwd: warning: could not sweep stray aliases: %v\n", err)
	}
	defer cleanupSystemState()

	silenceKubernetesLogging()
	program := tea.NewProgram(newRootModel(), tea.WithAltScreen())

	signalCh := make(chan os.Signal, 1)
	signal.Notify(signalCh, platformSignals()...)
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

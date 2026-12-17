package tui

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"mangahub/internal/backend"
	"mangahub/internal/catalog"
	"mangahub/internal/config"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type App struct {
	cfg config.Config
	api *APIClient
	app *tview.Application

	pages      *tview.Pages
	headerBar  *tview.TextView
	statusBar  *tview.TextView

	// Browser state
	searchInput   *tview.InputField
	mangaList     *tview.List
	mangaDetails  *tview.TextView
	addStatusDrop *tview.DropDown
	mangaItems    []catalog.Manga
	selectedManga *catalog.Manga

	// Library state
	libraryList   *tview.List
	libraryDetail *tview.TextView
	chapterInput  *tview.InputField
	libStatusDrop *tview.DropDown
	libraryItems  []backend.LibraryEntry
	selectedLib   *backend.LibraryEntry

	// Chat state
	roomInput *tview.InputField
	chatView  *tview.TextView
	chatInput *tview.InputField
	wsClient  *WSClient
	wsRoom    string

	// Notifications & Status
	notifView     *tview.TextView
	statusView    *tview.TextView
	notifications []string

	// Network lifecycle
	mu        sync.Mutex
	tcpClose  func()
	udpClient *UDPClient
	tcpState  string
	udpState  string
	wsState   string
}

func Run(cfg config.Config) error {
	a := &App{
		cfg:      cfg,
		api:      NewAPIClient(cfg.BackendHTTPURL),
		app:      tview.NewApplication(),
		pages:    tview.NewPages(),
		wsRoom:   "general",
		tcpState: "Disconnected",
		udpState: "Unsubscribed",
		wsState:  "Disconnected",
	}
	a.buildUI()
	return a.app.SetRoot(a.layout(), true).EnableMouse(true).Run()
}

func (a *App) layout() tview.Primitive {
	a.headerBar = tview.NewTextView().
		SetDynamicColors(true).
		SetText(" [yellow::b]MangaHub TUI[-] | F1:Browser  F2:Library  F3:Chat  F4:Notifications  F5:Status/Help  Ctrl+Q:Quit")

	a.statusBar = tview.NewTextView().
		SetDynamicColors(true).
		SetText(" [gray]Not logged in. Please sign in or register.[-]")

	root := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.headerBar, 1, 0, false).
		AddItem(a.pages, 0, 1, true).
		AddItem(a.statusBar, 1, 0, false)

	a.app.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		if event.Key() == tcell.KeyCtrlQ {
			a.cleanupConnections()
			a.app.Stop()
			return nil
		}
		if a.api.Token == "" {
			return event
		}
		switch event.Key() {
		case tcell.KeyF1:
			a.switchPage("browser")
			return nil
		case tcell.KeyF2:
			a.switchPage("library")
			a.refreshLibraryAsync()
			return nil
		case tcell.KeyF3:
			a.switchPage("chat")
			return nil
		case tcell.KeyF4:
			a.switchPage("notifications")
			return nil
		case tcell.KeyF5:
			a.switchPage("status")
			a.refreshStatusAsync()
			return nil
		}
		return event
	})

	return root
}

func (a *App) buildUI() {
	a.pages.AddPage("auth", a.buildAuthPage(), true, true)
	a.pages.AddPage("browser", a.buildBrowserPage(), true, false)
	a.pages.AddPage("library", a.buildLibraryPage(), true, false)
	a.pages.AddPage("chat", a.buildChatPage(), true, false)
	a.pages.AddPage("notifications", a.buildNotificationsPage(), true, false)
	a.pages.AddPage("status", a.buildStatusPage(), true, false)
}

func (a *App) switchPage(name string) {
	a.pages.SwitchToPage(name)
	a.updateHeader()
}

func (a *App) updateHeader() {
	user := "guest"
	if a.api.Username != "" {
		user = a.api.Username
	}
	a.mu.Lock()
	tcp, udp, ws := a.tcpState, a.udpState, a.wsState
	a.mu.Unlock()
	a.headerBar.SetText(fmt.Sprintf(
		" [yellow::b]MangaHub[-] (%s) | [aqua]F1[-]:Browser [aqua]F2[-]:Library [aqua]F3[-]:Chat [aqua]F4[-]:Alerts(%d) [aqua]F5[-]:Status | TCP:%s UDP:%s WS:%s",
		user, len(a.notifications), tcp, udp, ws,
	))
}

func (a *App) setStatus(msg string) {
	a.statusBar.SetText(" " + msg)
}

func (a *App) buildAuthPage() tview.Primitive {
	form := tview.NewForm()
	username := ""
	password := ""

	form.AddInputField("Username", "", 30, nil, func(text string) { username = text })
	form.AddPasswordField("Password", "", 30, '*', func(text string) { password = text })

	handleAuth := func(register bool) {
		a.setStatus("[yellow]Authenticating...[-]")
		go func() {
			var err error
			if register {
				err = a.api.Register(strings.TrimSpace(username), password)
			} else {
				err = a.api.Login(strings.TrimSpace(username), password)
			}
			a.app.QueueUpdateDraw(func() {
				if err != nil {
					a.setStatus(fmt.Sprintf("[red]Auth failed: %v[-]", err))
					return
				}
				a.setStatus(fmt.Sprintf("[green]Logged in as %s[-]", a.api.Username))
				a.startRealtimeConnections()
				a.switchPage("browser")
				a.searchMangaAsync("")
			})
		}()
	}

	form.AddButton("Login", func() { handleAuth(false) })
	form.AddButton("Register", func() { handleAuth(true) })
	form.SetBorder(true).SetTitle(" Login / Register (Tab to navigate, Enter to submit) ")

	wrap := tview.NewFlex().
		AddItem(nil, 0, 1, false).
		AddItem(tview.NewFlex().SetDirection(tview.FlexRow).
			AddItem(nil, 0, 1, false).
			AddItem(form, 11, 1, true).
			AddItem(nil, 0, 1, false), 60, 1, true).
		AddItem(nil, 0, 1, false)
	return wrap
}

func (a *App) buildBrowserPage() tview.Primitive {
	a.searchInput = tview.NewInputField().
		SetLabel("Search: ").
		SetFieldWidth(35)
	a.searchInput.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.searchMangaAsync(a.searchInput.GetText())
		}
	})

	searchBtn := tview.NewButton("Search").SetSelectedFunc(func() {
		a.searchMangaAsync(a.searchInput.GetText())
	})

	topBar := tview.NewFlex().
		AddItem(a.searchInput, 0, 1, true).
		AddItem(searchBtn, 10, 0, false)
	topBar.SetBorder(true).SetTitle(" Manga Search (HTTP -> gRPC) ")

	a.mangaList = tview.NewList().ShowSecondaryText(true)
	a.mangaList.SetBorder(true).SetTitle(" Catalog Results ")
	a.mangaList.SetSelectedFunc(func(idx int, _ string, _ string, _ rune) {
		if idx >= 0 && idx < len(a.mangaItems) {
			a.loadMangaDetailAsync(a.mangaItems[idx].ID)
		}
	})

	a.mangaDetails = tview.NewTextView().SetDynamicColors(true).SetWrap(true)
	a.mangaDetails.SetBorder(true).SetTitle(" Manga Details ")
	a.mangaDetails.SetText("Select a manga on the left and press Enter to load details via gRPC.")

	a.addStatusDrop = tview.NewDropDown().
		SetLabel("Status: ").
		SetOptions([]string{"plan-to-read", "reading", "completed"}, nil).
		SetCurrentOption(0)

	addBtn := tview.NewButton("Add to Library").SetSelectedFunc(func() {
		if a.selectedManga == nil {
			a.setStatus("[red]Select a manga first[-]")
			return
		}
		_, status := a.addStatusDrop.GetCurrentOption()
		mangaID := a.selectedManga.ID
		a.setStatus("[yellow]Adding to library...[-]")
		go func() {
			_, err := a.api.AddToLibrary(mangaID, status)
			a.app.QueueUpdateDraw(func() {
				if err != nil {
					a.setStatus(fmt.Sprintf("[red]Add failed: %v[-]", err))
					return
				}
				a.setStatus(fmt.Sprintf("[green]Added %s (%s) to library[-]", mangaID, status))
			})
		}()
	})

	addRow := tview.NewFlex().
		AddItem(a.addStatusDrop, 0, 1, false).
		AddItem(addBtn, 18, 0, false)
	addRow.SetBorder(true).SetTitle(" Add to Personal Library ")

	rightCol := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.mangaDetails, 0, 1, false).
		AddItem(addRow, 5, 0, false)

	body := tview.NewFlex().
		AddItem(a.mangaList, 0, 1, true).
		AddItem(rightCol, 0, 1, false)

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(topBar, 3, 0, false).
		AddItem(body, 0, 1, true)
}

func (a *App) buildLibraryPage() tview.Primitive {
	a.libraryList = tview.NewList().ShowSecondaryText(true)
	a.libraryList.SetBorder(true).SetTitle(" My Library (Enter to select) ")
	a.libraryList.SetSelectedFunc(func(idx int, _ string, _ string, _ rune) {
		if idx >= 0 && idx < len(a.libraryItems) {
			entry := a.libraryItems[idx]
			a.selectedLib = &entry
			a.renderSelectedLibraryEntry()
			a.chapterInput.SetText(strconv.Itoa(int(entry.CurrentChapter)))
		}
	})

	a.libraryDetail = tview.NewTextView().SetDynamicColors(true).SetWrap(true)
	a.libraryDetail.SetBorder(true).SetTitle(" Selected Entry ")
	a.libraryDetail.SetText("Select a library entry on the left.")

	a.chapterInput = tview.NewInputField().SetLabel("Chapter: ").SetFieldWidth(10)
	a.libStatusDrop = tview.NewDropDown().
		SetLabel("Status: ").
		SetOptions([]string{"reading", "plan-to-read", "completed"}, nil).
		SetCurrentOption(0)

	updateBtn := tview.NewButton("Update Progress").SetSelectedFunc(func() {
		if a.selectedLib == nil {
			a.setStatus("[red]Select a library item first[-]")
			return
		}
		ch, err := strconv.Atoi(strings.TrimSpace(a.chapterInput.GetText()))
		if err != nil {
			a.setStatus("[red]Chapter must be an integer[-]")
			return
		}
		_, status := a.libStatusDrop.GetCurrentOption()
		mangaID := a.selectedLib.MangaID
		a.setStatus("[yellow]Updating progress...[-]")
		go func() {
			updated, err := a.api.UpdateProgress(mangaID, int32(ch), status)
			a.app.QueueUpdateDraw(func() {
				if err != nil {
					a.setStatus(fmt.Sprintf("[red]Update failed: %v[-]", err))
					return
				}
				a.setStatus(fmt.Sprintf("[green]Updated %s to ch %d (v%d); TCP push sent[-]", mangaID, updated.CurrentChapter, updated.Version))
				a.refreshLibraryAsync()
			})
		}()
	})

	refreshBtn := tview.NewButton("Refresh").SetSelectedFunc(func() {
		a.refreshLibraryAsync()
	})

	controls := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.chapterInput, 1, 0, true).
		AddItem(a.libStatusDrop, 1, 0, false).
		AddItem(tview.NewFlex().AddItem(updateBtn, 18, 0, false).AddItem(refreshBtn, 12, 0, false), 1, 0, false)
	controls.SetBorder(true).SetTitle(" Update Chapter (HTTP PUT + TCP Sync) ")

	right := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(a.libraryDetail, 0, 1, false).
		AddItem(controls, 6, 0, false)

	return tview.NewFlex().
		AddItem(a.libraryList, 0, 1, true).
		AddItem(right, 0, 1, false)
}

func (a *App) buildChatPage() tview.Primitive {
	a.roomInput = tview.NewInputField().SetLabel("Room: ").SetText(a.wsRoom).SetFieldWidth(20)
	joinBtn := tview.NewButton("Join Room").SetSelectedFunc(func() {
		room := strings.TrimSpace(a.roomInput.GetText())
		if room == "" {
			room = "general"
		}
		a.connectWSAsync(room)
	})
	discBtn := tview.NewButton("Disconnect").SetSelectedFunc(func() {
		a.disconnectWS()
	})

	top := tview.NewFlex().
		AddItem(a.roomInput, 0, 1, false).
		AddItem(joinBtn, 12, 0, false).
		AddItem(discBtn, 14, 0, false)
	top.SetBorder(true).SetTitle(" Discussion Room (WebSocket) ")

	a.chatView = tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(true)
	a.chatView.SetBorder(true).SetTitle(" Live Messages ")

	a.chatInput = tview.NewInputField().SetLabel("Message: ")
	a.chatInput.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.sendChatMessage()
		}
	})
	sendBtn := tview.NewButton("Send").SetSelectedFunc(func() {
		a.sendChatMessage()
	})

	bottom := tview.NewFlex().
		AddItem(a.chatInput, 0, 1, true).
		AddItem(sendBtn, 10, 0, false)
	bottom.SetBorder(true)

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(top, 3, 0, false).
		AddItem(a.chatView, 0, 1, false).
		AddItem(bottom, 3, 0, true)
}

func (a *App) buildNotificationsPage() tview.Primitive {
	a.notifView = tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(true)
	a.notifView.SetBorder(true).SetTitle(" New-Chapter UDP Notifications ")
	a.notifView.SetText("Waiting for UDP new_chapter datagrams...\n")

	subBtn := tview.NewButton("Subscribe UDP").SetSelectedFunc(func() {
		a.subscribeUDPAsync(true)
	})
	unsubBtn := tview.NewButton("Unsubscribe UDP").SetSelectedFunc(func() {
		a.subscribeUDPAsync(false)
	})

	bar := tview.NewFlex().
		AddItem(subBtn, 18, 0, false).
		AddItem(unsubBtn, 20, 0, false)

	return tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(bar, 3, 0, false).
		AddItem(a.notifView, 0, 1, true)
}

func (a *App) buildStatusPage() tview.Primitive {
	a.statusView = tview.NewTextView().SetDynamicColors(true).SetWrap(true)
	a.statusView.SetBorder(true).SetTitle(" Connection Status & Help ")
	return a.statusView
}

func (a *App) searchMangaAsync(query string) {
	a.setStatus("[yellow]Searching catalog via gRPC...[-]")
	go func() {
		items, err := a.api.SearchManga(query)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("[red]Search error: %v[-]", err))
				return
			}
			a.mangaItems = items
			a.mangaList.Clear()
			for _, m := range items {
				a.mangaList.AddItem(m.Title, fmt.Sprintf("%s | %s | %d ch", m.Author, m.Status, m.TotalChapters), 0, nil)
			}
			a.setStatus(fmt.Sprintf("[green]Loaded %d manga[-]", len(items)))
		})
	}()
}

func (a *App) loadMangaDetailAsync(id string) {
	a.setStatus("[yellow]Fetching manga details...[-]")
	go func() {
		m, cacheHdr, err := a.api.GetManga(id)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("[red]Detail error: %v[-]", err))
				return
			}
			a.selectedManga = &m
			a.mangaDetails.SetText(fmt.Sprintf(
				"[yellow::b]%s[-]\n[aqua]ID:[-] %s\n[aqua]Author:[-] %s\n[aqua]Genres:[-] %s\n[aqua]Status:[-] %s\n[aqua]Total Chapters:[-] %d\n[aqua]X-Cache:[-] %s\n\n%s",
				m.Title, m.ID, m.Author, m.Genres, m.Status, m.TotalChapters, cacheHdr, m.Description,
			))
			a.setStatus(fmt.Sprintf("[green]Loaded %s (X-Cache: %s)[-]", m.Title, cacheHdr))
		})
	}()
}

func (a *App) refreshLibraryAsync() {
	go func() {
		items, err := a.api.ListLibrary()
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("[red]Library error: %v[-]", err))
				return
			}
			a.libraryItems = items
			a.libraryList.Clear()
			for _, e := range items {
				title := e.Title
				if title == "" {
					title = e.MangaID
				}
				a.libraryList.AddItem(title, fmt.Sprintf("Ch %d/%d | %s | v%d", e.CurrentChapter, e.TotalChapters, e.Status, e.Version), 0, nil)
				if a.selectedLib != nil && a.selectedLib.MangaID == e.MangaID {
					cp := e
					a.selectedLib = &cp
					a.renderSelectedLibraryEntry()
				}
			}
		})
	}()
}

func (a *App) renderSelectedLibraryEntry() {
	if a.selectedLib == nil {
		return
	}
	e := a.selectedLib
	title := e.Title
	if title == "" {
		title = e.MangaID
	}
	a.libraryDetail.SetText(fmt.Sprintf(
		"[yellow::b]%s[-]\n[aqua]Manga ID:[-] %s\n[aqua]Status:[-] %s\n[aqua]Current Chapter:[-] %d / %d\n[aqua]Version:[-] %d\n[aqua]Updated:[-] %s",
		title, e.MangaID, e.Status, e.CurrentChapter, e.TotalChapters, e.Version, e.UpdatedAt.Format(time.RFC822),
	))
}

func (a *App) startRealtimeConnections() {
	// TCP progress sync
	go func() {
		closeFn, err := StartTCPListener(a.cfg.BackendTCPAddr, a.api.Token, a.api.SessionID,
			func(ev backend.TCPProgressEvent) {
				a.app.QueueUpdateDraw(func() {
					a.setStatus(fmt.Sprintf("[aqua]TCP Sync: %s -> ch %d (v%d)[-]", ev.MangaID, ev.Chapter, ev.Version))
					a.refreshLibraryAsync()
				})
			},
			func(st string) {
				a.app.QueueUpdateDraw(func() {
					a.mu.Lock()
					a.tcpState = st
					a.mu.Unlock()
					a.updateHeader()
				})
			},
		)
		if err != nil {
			a.app.QueueUpdateDraw(func() {
				a.mu.Lock()
				a.tcpState = "Error"
				a.mu.Unlock()
				a.updateHeader()
			})
			return
		}
		a.mu.Lock()
		a.tcpClose = closeFn
		a.mu.Unlock()
	}()

	// UDP notifications
	go func() {
		uc, err := NewUDPClient(a.cfg.BackendUDPAddr, a.api.Token)
		if err != nil {
			return
		}
		a.mu.Lock()
		a.udpClient = uc
		a.mu.Unlock()
		go uc.Listen(
			func(ev backend.UDPChapterEvent) {
				a.app.QueueUpdateDraw(func() {
					line := fmt.Sprintf("[%s] NEW CHAPTER: %s (%s) -> Chapter %d", time.Now().Format("15:04:05"), ev.Title, ev.MangaID, ev.Chapter)
					a.notifications = append(a.notifications, line)
					fmt.Fprintf(a.notifView, "[green]%s[-]\n", line)
					a.setStatus(fmt.Sprintf("[green::b]UDP Alert: %s Chapter %d released![-]", ev.MangaID, ev.Chapter))
					a.updateHeader()
				})
			},
			func(ack string) {
				a.app.QueueUpdateDraw(func() {
					a.mu.Lock()
					if ack == "subscribed" {
						a.udpState = "Subscribed"
					} else {
						a.udpState = "Unsubscribed"
					}
					a.mu.Unlock()
					a.updateHeader()
				})
			},
		)
		_ = uc.Subscribe()
	}()

	// Default WebSocket chat room
	a.connectWSAsync("general")
}

func (a *App) subscribeUDPAsync(sub bool) {
	a.mu.Lock()
	uc := a.udpClient
	a.mu.Unlock()
	if uc == nil {
		a.setStatus("[red]UDP client not initialized[-]")
		return
	}
	go func() {
		var err error
		if sub {
			err = uc.Subscribe()
		} else {
			err = uc.Unsubscribe()
		}
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("[red]UDP error: %v[-]", err))
			} else if sub {
				a.setStatus("[green]Sent UDP subscribe datagram[-]")
			} else {
				a.setStatus("[yellow]Sent UDP unsubscribe datagram[-]")
			}
		})
	}()
}

func (a *App) connectWSAsync(room string) {
	a.disconnectWS()
	a.wsRoom = room
	go func() {
		wc, err := ConnectWS(a.cfg.BackendHTTPURL, a.api.Token, room,
			func(msg backend.WSChatMessage) {
				a.app.QueueUpdateDraw(func() {
					fmt.Fprintf(a.chatView, "[gray]%s[-] [yellow]%s[-]: %s\n", msg.Room, msg.Sender, msg.Text)
				})
			},
			func(st string) {
				a.app.QueueUpdateDraw(func() {
					a.mu.Lock()
					a.wsState = st
					a.mu.Unlock()
					a.updateHeader()
				})
			},
		)
		a.app.QueueUpdateDraw(func() {
			if err != nil {
				a.setStatus(fmt.Sprintf("[red]WS connect failed: %v[-]", err))
				return
			}
			a.mu.Lock()
			a.wsClient = wc
			a.wsState = "Room:" + room
			a.mu.Unlock()
			a.chatView.Clear()
			fmt.Fprintf(a.chatView, "[green]Joined room %q[-]\n", room)
			a.updateHeader()
		})
	}()
}

func (a *App) disconnectWS() {
	a.mu.Lock()
	wc := a.wsClient
	a.wsClient = nil
	a.wsState = "Disconnected"
	a.mu.Unlock()
	if wc != nil {
		_ = wc.Close()
	}
	a.updateHeader()
}

func (a *App) sendChatMessage() {
	text := strings.TrimSpace(a.chatInput.GetText())
	if text == "" {
		return
	}
	a.mu.Lock()
	wc := a.wsClient
	a.mu.Unlock()
	if wc == nil {
		a.setStatus("[red]Not connected to a chat room[-]")
		return
	}
	a.chatInput.SetText("")
	go func() {
		if err := wc.Send(text); err != nil {
			a.app.QueueUpdateDraw(func() {
				a.setStatus(fmt.Sprintf("[red]WS send failed: %v[-]", err))
			})
		}
	}()
}

func (a *App) refreshStatusAsync() {
	go func() {
		health, err := a.api.Health()
		a.app.QueueUpdateDraw(func() {
			a.mu.Lock()
			tcp, udp, ws := a.tcpState, a.udpState, a.wsState
			a.mu.Unlock()

			healthStr := "reachable"
			if err != nil {
				healthStr = fmt.Sprintf("error: %v", err)
			} else if r, ok := health["redis_available"]; ok {
				healthStr = fmt.Sprintf("ok (redis_available=%v, udp_subscribers=%v)", r, health["udp_subscribers"])
			}

			a.statusView.SetText(fmt.Sprintf(
				"[yellow::b]MangaHub Connection Status[-]\n"+
					"User: %s (ID %d, Session %s)\n"+
					"HTTP API: %s (%s)\n"+
					"TCP Sync (%s): %s\n"+
					"UDP Alerts (%s): %s\n"+
					"WebSocket Chat: %s\n\n"+
					"[yellow::b]Keyboard Shortcuts[-]\n"+
					"F1: Manga Browser & Details\n"+
					"F2: Personal Library & Chapter Progress\n"+
					"F3: Live Discussion Rooms (WebSocket)\n"+
					"F4: UDP New-Chapter Notifications\n"+
					"F5: Connection Status & Help\n"+
					"Tab / Shift+Tab: Move focus between panels/fields\n"+
					"Ctrl+Q: Quit MangaHub TUI",
				a.api.Username, a.api.UserID, a.api.SessionID,
				a.cfg.BackendHTTPURL, healthStr,
				a.cfg.BackendTCPAddr, tcp,
				a.cfg.BackendUDPAddr, udp,
				ws,
			))
		})
	}()
}

func (a *App) cleanupConnections() {
	a.mu.Lock()
	tcpClose := a.tcpClose
	uc := a.udpClient
	wc := a.wsClient
	a.mu.Unlock()
	if tcpClose != nil {
		tcpClose()
	}
	if uc != nil {
		_ = uc.Close()
	}
	if wc != nil {
		_ = wc.Close()
	}
}

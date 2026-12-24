import SwiftUI

@main
struct RadioApp: App {
    @StateObject private var session: SessionModel
    @StateObject private var player: PlayerModel

    init() {
        let s = SessionModel()
        _session = StateObject(wrappedValue: s)
        _player = StateObject(wrappedValue: PlayerModel(api: { s.api }, signedIn: { s.signedIn }))
    }

    var body: some Scene {
        WindowGroup {
            RootView()
                .environmentObject(session)
                .environmentObject(player)
                .tint(Color(hex: session.site?.accentColor) ?? .accentColor)
                .task { await session.load() }
                .onChange(of: session.signedIn) { was, now in
                    // A session belongs to one person: stop what the last one was playing.
                    if was && !now { player.stop() }
                }
        }
        #if os(macOS)
        .defaultSize(width: 1000, height: 720)
        .commands {
            CommandMenu("Playback") {
                Button("Play or Pause") { player.toggle() }.keyboardShortcut(.space, modifiers: [])
                Button("Next") { player.next() }.keyboardShortcut(.rightArrow, modifiers: .command)
                Button("Previous") { player.previous() }.keyboardShortcut(.leftArrow, modifiers: .command)
            }
        }
        #endif
    }
}

/// The tabs, with the mini player above the tab bar.
struct RootView: View {
    @EnvironmentObject private var session: SessionModel
    @EnvironmentObject private var player: PlayerModel
    @State private var tab = Tab.browse
    @State private var showPlayer = false
    @State private var showSignIn = false
    @State private var browsePath = NavigationPath()

    enum Tab: Hashable { case browse, search, account }

    var body: some View {
        TabView(selection: $tab) {
            NavigationStack(path: $browsePath) { BrowseView() }
                .tabItem { Label("Browse", systemImage: "square.grid.2x2") }
                .tag(Tab.browse)
            NavigationStack { SearchView() }
                .tabItem { Label("Search", systemImage: "magnifyingglass") }
                .tag(Tab.search)
            NavigationStack { AccountView() }
                .tabItem { Label("Account", systemImage: "person.crop.circle") }
                .tag(Tab.account)
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if player.current != nil {
                MiniPlayer { showPlayer = true }
                    #if os(iOS)
                    .padding(.bottom, 49) // above the tab bar
                    #endif
            }
        }
        #if os(iOS)
        .fullScreenCover(isPresented: $showPlayer) { NowPlayingView() }
        #else
        .sheet(isPresented: $showPlayer) { NowPlayingView().frame(minWidth: 480, minHeight: 640) }
        #endif
        .sheet(isPresented: $showSignIn) { SignInView() }
        .overlay {
            if !session.loaded { ProgressView() }
        }
        .onOpenURL { url in
            if let link = DeepLink(url: url) { open(link) }
        }
        #if DEBUG
        // `-deepLink <url>` at launch: opens a screen without the system's "Open in" prompt (screenshots).
        .task {
            guard let s = UserDefaults.standard.string(forKey: "deepLink"), let u = URL(string: s), let link = DeepLink(url: u) else { return }
            try? await Task.sleep(for: .seconds(1))
            open(link)
            if case .release(_, true) = link {
                try? await Task.sleep(for: .seconds(3))
                showPlayer = UserDefaults.standard.bool(forKey: "openPlayer")
            }
        }
        #endif
    }

    private func open(_ link: DeepLink) {
        showPlayer = false
        switch link {
        case .artist(let slug):
            tab = .browse
            browsePath.append(Route.artist(slug))
        case .release(let id, let play):
            tab = .browse
            browsePath.append(Route.release(id))
            if play {
                Task {
                    guard let r = try? await session.api.release(id: id) else { return }
                    let tracks = r.tracks.filter(\.isLive)
                    if let first = tracks.first { player.play(first, in: tracks) }
                }
            }
        case .signIn:
            if !session.signedIn { showSignIn = true }
        case .player:
            if player.current != nil { showPlayer = true }
        }
    }
}

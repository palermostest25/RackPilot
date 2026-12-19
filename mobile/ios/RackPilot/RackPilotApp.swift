import BackgroundTasks
import SwiftUI
import UserNotifications

final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    func application(_ application: UIApplication, didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        Alerts.registerCategories()
        BGTaskScheduler.shared.register(forTaskWithIdentifier: Alerts.refreshTask, using: nil) { task in
            Alerts.scheduleRefresh()
            let work = Task {
                await Alerts.sync()
                task.setTaskCompleted(success: true)
            }
            task.expirationHandler = { work.cancel() }
        }
        return true
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .list, .sound]
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        guard let key = response.notification.request.content.userInfo["key"] as? String,
              let tag = response.notification.request.content.userInfo["tag"] as? String,
              [Alerts.delayAction, Alerts.skipAction].contains(response.actionIdentifier) else { return }
        await Alerts.handle(action: response.actionIdentifier, key: key, tag: tag)
    }
}

@main
struct RackPilotApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @StateObject private var model = AppModel()
    @Environment(\.scenePhase) private var phase

    var body: some Scene {
        WindowGroup {
            Group {
                if model.paired {
                    HomeView()
                } else {
                    PairView()
                }
            }
            .environmentObject(model)
            .onOpenURL { url in
                if !model.paired, let link = PairLink.parse(url.absoluteString) { model.pair(link) }
            }
            .onChange(of: phase) { _, p in
                model.foreground(p == .active)
                if p == .background { Alerts.scheduleRefresh() }
            }
        }
    }
}

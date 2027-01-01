// iOS 27 refuses to open an app built with its SDK unless it uses scenes; the Expo 55 template does not.
// Moves the window from AppDelegate to a SceneDelegate. Drop this once the Expo template does it itself.
const { withAppDelegate, withInfoPlist } = require('expo/config-plugins');

const START = /\n#if os\(iOS\) \|\| os\(tvOS\)\n\s*window = UIWindow\(frame: UIScreen\.main\.bounds\)\n\s*factory\.startReactNative\([\s\S]*?launchOptions: launchOptions\)\n#endif\n/;
const SCENE = `
class SceneDelegate: UIResponder, UIWindowSceneDelegate {
  var window: UIWindow?

  func scene(_ scene: UIScene, willConnectTo session: UISceneSession, options connectionOptions: UIScene.ConnectionOptions) {
    guard let windowScene = scene as? UIWindowScene, let app = UIApplication.shared.delegate as? AppDelegate else { return }
    let window = UIWindow(windowScene: windowScene)
    self.window = window
    app.window = window
    var launchOptions: [UIApplication.LaunchOptionsKey: Any] = [:]
    // A link that opens the app arrives only here; iOS no longer calls the app delegate for it. Told before the start,
    // so expo-linking has it as the first address.
    if let url = connectionOptions.urlContexts.first?.url {
      launchOptions[.url] = url
      _ = app.application(UIApplication.shared, open: url, options: [:])
    }
    for activity in connectionOptions.userActivities {
      _ = app.application(UIApplication.shared, continue: activity, restorationHandler: { _ in })
    }
    app.reactNativeFactory?.startReactNative(withModuleName: "main", in: window, launchOptions: launchOptions)
  }

  func scene(_ scene: UIScene, openURLContexts contexts: Set<UIOpenURLContext>) {
    guard let app = UIApplication.shared.delegate as? AppDelegate else { return }
    for context in contexts { _ = app.application(UIApplication.shared, open: context.url, options: [:]) }
  }

  func scene(_ scene: UIScene, continue userActivity: NSUserActivity) {
    guard let app = UIApplication.shared.delegate as? AppDelegate else { return }
    _ = app.application(UIApplication.shared, continue: userActivity, restorationHandler: { _ in })
  }
}
`;

module.exports = (config) => withInfoPlist(withAppDelegate(config, (c) => {
  const code = c.modResults.contents;
  if (code.includes('class SceneDelegate')) return c;
  if (!START.test(code)) throw new Error('with-scene: the AppDelegate template changed, check plugins/with-scene.cjs');
  c.modResults.contents = code.replace(START, '\n') + SCENE;
  return c;
}), (c) => {
  c.modResults.UIApplicationSceneManifest = {
    UIApplicationSupportsMultipleScenes: false,
    UISceneConfigurations: { UIWindowSceneSessionRoleApplication: [{ UISceneConfigurationName: 'Default', UISceneDelegateClassName: '$(PRODUCT_MODULE_NAME).SceneDelegate' }] },
  };
  return c;
});

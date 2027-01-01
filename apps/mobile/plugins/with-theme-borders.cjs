// React Native 0.83 picks a border's colour by the phone's theme instead of the window's (RCTViewComponentView
// invalidateLayer: the background is resolved against the view, the border is not). With the app on black and the phone
// on light, a border turned white at its first update. This runs that method under the view's own theme.
const { withAppDelegate } = require('expo/config-plugins');

const CALL = '    let delegate = ReactNativeDelegate()\n';
const CODE = `
enum ThemeBorders {
  static func install() {
    let name = NSSelectorFromString("invalidateLayer")
    guard let view = NSClassFromString("RCTViewComponentView"), let method = class_getInstanceMethod(view, name) else { return }
    typealias Draw = @convention(c) (UIView, Selector) -> Void
    let draw = unsafeBitCast(method_getImplementation(method), to: Draw.self)
    let themed: @convention(block) (UIView) -> Void = { view in view.traitCollection.performAsCurrent { draw(view, name) } }
    method_setImplementation(method, imp_implementationWithBlock(themed))
  }
}
`;

module.exports = (config) => withAppDelegate(config, (c) => {
  const code = c.modResults.contents;
  if (code.includes('enum ThemeBorders')) return c;
  if (!code.includes(CALL)) throw new Error('with-theme-borders: the AppDelegate template changed, check plugins/with-theme-borders.cjs');
  c.modResults.contents = code.replace(CALL, `    ThemeBorders.install()\n${CALL}`) + CODE;
  return c;
});

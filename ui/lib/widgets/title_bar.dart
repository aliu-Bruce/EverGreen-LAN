// 自绘标题栏:窗口去掉系统边框后,标题、拖动与窗口按钮全部自己画。
// 原生侧只保留三件事——移动/缩放交给窗口管理器、最小化最大化关闭、
// 报告最大化状态;三平台共用同一条 eglan/window 方法通道。
import 'dart:async';
import 'dart:io';

import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../core/app_state.dart';
import '../theme.dart';
import 'symbols.dart';

/// 窗口原生操作入口。方法名在三个 runner 中保持一致,缺实现时静默降级。
class EgWindow {
  static const MethodChannel _channel = MethodChannel('eglan/window');

  /// 桌面三平台都改为无边框 + 自绘标题栏;其余平台仍由系统提供窗口装饰。
  static bool get framed => Platform.isWindows || Platform.isMacOS || Platform.isLinux;

  /// 三平台的窗口都没有系统缩放边框,四周的缩放把手必须自己补。
  static bool get needsResizeHandles => Platform.isLinux || Platform.isWindows || Platform.isMacOS;

  /// 三平台标题栏都由 Flutter 自己画。macOS 已去掉 .titled,不再有属于
  /// AppKit 的顶部保留带,标题行从窗口第一像素开始。
  static double get reservedTopInset => 0;

  /// 标题栏总高:可视行高加上 macOS 让给系统的那一条。
  static double get titleBarHeight => EgTitleBar.height + reservedTopInset;

  /// 发送一条原生调用;返回原生是否受理。调用方对关键动作(隐藏到托盘、
  /// 退出)要据此回退,别让未实现的平台把按钮点成摆设。
  static Future<bool> _send(String method, [Object? argument]) async {
    try {
      await _channel.invokeMethod<void>(method, argument);
      return true;
    } on PlatformException {
      // 原生侧未就绪时降级:窗口仍在,只是少了这条捷径。
      return false;
    } on MissingPluginException {
      // 同上。
      return false;
    }
  }

  /// 打开外部链接(检查更新用);失败返回 false 供界面复制链接兜底。
  static Future<bool> openUrl(String url) => _send('openUrl', url);

  /// 系统文件选择(非 Windows 平台走原生通道;Windows 由核心对话框负责)。
  static Future<String?> pickFile(String title) => _pick('pickFile', {'title': title});

  /// 系统文件夹选择(非 Windows 走原生通道;Windows 由核心对话框负责)。
  static Future<String?> pickFolder(String title) => _pick('pickFolder', {'title': title});

  /// 系统保存对话框;name 为建议文件名。
  static Future<String?> pickSave(String title, String name) => _pick('pickSave', {'title': title, 'name': name});

  static Future<String?> _pick(String method, Object? argument) async {
    try {
      return await _channel.invokeMethod<String>(method, argument);
    } on PlatformException {
      return null;
    } on MissingPluginException {
      return null;
    }
  }

  /// 托盘菜单文案(Windows 托盘菜单用,随语言切换同步)。
  static Future<void> setTrayLabels(String show, String quit) =>
      _send('setTrayLabels', {'show': show, 'quit': quit});

  /// 期望的窗口圆角(px,已按圆角缩放换算);原生能调的平台据此同步。
  static Future<void> setCornerRadius(double radius) => _send('setCornerRadius', radius);

  static Future<void> minimize() => _send('minimize');

  static Future<void> maximizeToggle() => _send('maximizeToggle');

  static Future<void> close() => _send('close');

  static Future<void> startMove() => _send('startMove');

  /// edge 取 n/s/e/w/ne/nw/se/sw,与原生的窗口边缘一一对应。
  static Future<void> startResize(String edge) => _send('startResize', edge);

  /// 最大化状态:原生没有可订阅的上行事件,退一步用轮询跟随。
  static Future<bool> isMaximized() async {
    try {
      return await _channel.invokeMethod<bool>('isMaximized') ?? false;
    } on PlatformException {
      return false;
    } on MissingPluginException {
      return false;
    }
  }

  /// 把原生窗口的底色设成页面底色。macOS 圆角外沿与 Windows 11 的 1px
  /// 边框会露出系统底色,同步之后这些缝隙与页面连成一片。
  static Future<void> setBackdrop(Color color) =>
      _send('setBackdrop', color.toARGB32());

  /// 原生 → Dart 事件回调:窗口隐藏到托盘/从托盘恢复。
  static void Function(bool hidden)? onTrayVisibility;

  /// 原生 → Dart 事件回调:用户把文件拖到窗口上松手。
  static void Function(List<String> paths)? onFilesDropped;

  /// 注册原生侧事件回调(应用启动时调用一次)。
  static void initNativeEvents() {
    _channel.setMethodCallHandler((call) async {
      switch (call.method) {
        case 'trayVisibilityChanged':
          onTrayVisibility?.call(call.arguments == true);
        case 'filesDropped':
          final args = call.arguments;
          if (args is List) {
            onFilesDropped?.call(args.map((e) => e.toString()).toList());
          }
      }
    });
  }

  /// 关闭窗口时隐藏到托盘(由设置项驱动;false 时关闭即退出)。
  static Future<void> setCloseToTray(bool v) => _send('setCloseToTray', v);

  /// 隐藏窗口到托盘(主窗口保持运行,托盘图标出现)。未实现时返回 false。
  static Future<bool> hideToTray() => _send('hideToTray');

  /// 从托盘恢复主窗口。
  static Future<bool> showWindow() => _send('showWindow');

  /// 无条件退出应用(绕过托盘隐藏)。未实现时返回 false,调用方应回退到 close。
  static Future<bool> quitApp() => _send('quit');

  /// 系统通知气泡(托盘图标上)。
  static Future<void> notify(String title, String body) =>
      _send('notify', {'title': title, 'body': body});
}

/// 自绘标题栏:左边是标题与整片拖动区,右边是三个窗口按钮。
class EgTitleBar extends StatefulWidget {
  const EgTitleBar({super.key});

  /// 标题行可视高度;整条占位见 [EgWindow.titleBarHeight]。
  static const double height = 44;

  /// 右侧按钮簇宽度(3 × 46)。三平台的拖动区都按它让位。
  static const double buttonsWidth = 138;

  @override
  State<EgTitleBar> createState() => _EgTitleBarState();
}

class _EgTitleBarState extends State<EgTitleBar> {
  bool _maximized = false;
  int? _backdrop;
  String? _trayLabels;
  double? _corner;

  @override
  void initState() {
    super.initState();
    _followMaximize();
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final c = Eg.of(context).c;
    // 主题切换后重新同步原生底色;同一颜色只发一次。
    final bg = c.bg;
    final argb = bg.toARGB32();
    if (argb != _backdrop) {
      _backdrop = argb;
      unawaited(EgWindow.setBackdrop(bg));
    }
    // 窗口圆角跟随圆角缩放(以标准 12px 为基数);变化才发。
    final corner = c.r(12);
    if (corner != _corner) {
      _corner = corner;
      unawaited(EgWindow.setCornerRadius(corner));
    }
    // 托盘菜单文案随语言同步一次。
    final app = AppState.of(context);
    final labels = '${app.langs.t('tray.show')}|${app.langs.t('tray.quit')}';
    if (labels != _trayLabels) {
      _trayLabels = labels;
      unawaited(EgWindow.setTrayLabels(app.langs.t('tray.show'), app.langs.t('tray.quit')));
    }
  }

  // 轮询跟随最大化状态:原生侧没有状态变化的上行事件。
  Future<void> _followMaximize() async {
    while (mounted) {
      final next = await EgWindow.isMaximized();
      if (!mounted) return;
      if (next != _maximized) setState(() => _maximized = next);
      await Future<void>.delayed(const Duration(milliseconds: 500));
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final app = AppState.of(context);
    return Container(
      height: EgWindow.titleBarHeight,
      padding: EdgeInsets.only(top: EgWindow.reservedTopInset),
      // 透明底:背景渐变光贯通到窗口上缘,标题栏与正文连成一片。
      child: Row(
        children: [
          // 拖动区:按下即把指针交给窗口管理器,移动全程由系统接管。
          Expanded(
            child: Listener(
              behavior: HitTestBehavior.opaque,
              onPointerDown: (event) {
                if (event.kind == PointerDeviceKind.touch ||
                    (event.buttons & kPrimaryMouseButton) != 0) {
                  EgWindow.startMove();
                }
              },
              child: MouseRegion(
                cursor: SystemMouseCursors.move,
                child: Padding(
                  padding: const EdgeInsets.only(left: 14),
                  child: Row(
                    children: [
                      const SizedBox(
                        width: 15,
                        height: 15,
                        child: Image(image: AssetImage('assets/icon/icon.png'), fit: BoxFit.cover),
                      ),
                      const SizedBox(width: 8),
                      Text('EverGreen LAN', style: egText(c, size: 12, color: c.muted)),
                    ],
                  ),
                ),
              ),
            ),
          ),
          SizedBox(
            width: EgTitleBar.buttonsWidth,
            child: Row(
              children: [
                _TitleButton(icon: Symbols.remove_rounded, onPress: EgWindow.minimize),
                _TitleButton(
                  icon: _maximized ? Symbols.filter_none_rounded : Symbols.crop_square_rounded,
                  onPress: EgWindow.maximizeToggle,
                ),
                _TitleButton(
                  icon: Symbols.close_rounded,
                  danger: true,
                  // 关闭按钮默认隐藏到托盘(设置可改为直接退出);
                  // 当前平台没有托盘实现时回退到正常关闭,按钮不能点不动。
                  onPress: () async {
                    if (!app.prefs.closeToTray) {
                      await EgWindow.close();
                      return;
                    }
                    if (!await EgWindow.hideToTray()) await EgWindow.close();
                  },
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// 窗口按钮:悬停时才出底色,关闭键染品牌红并反白图标。
//
// 用 Listener 而不是 GestureDetector:按下与抬起都在原处完成才算一次点击,
// 按下瞬间不做判断,因此不会因为指针抖了几像素就被判成拖动而丢掉这次点击。
class _TitleButton extends StatefulWidget {
  final IconData icon;
  final bool danger;
  final VoidCallback onPress;
  const _TitleButton({required this.icon, required this.onPress, this.danger = false});

  @override
  State<_TitleButton> createState() => _TitleButtonState();
}

class _TitleButtonState extends State<_TitleButton> {
  bool _hover = false;

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final bg = !_hover ? Colors.transparent : (widget.danger ? c.bad : c.panel2);
    final fg = _hover && widget.danger ? Colors.white : c.muted;
    return MouseRegion(
      cursor: SystemMouseCursors.click,
      onEnter: (_) => setState(() => _hover = true),
      onExit: (_) => setState(() => _hover = false),
      child: Listener(
        behavior: HitTestBehavior.opaque,
        onPointerUp: (_) => widget.onPress(),
        child: Container(
          width: EgTitleBar.buttonsWidth / 3,
          alignment: Alignment.center,
          decoration: BoxDecoration(color: bg),
          child: Icon(widget.icon, size: 18, color: fg, weight: 600),
        ),
      ),
    );
  }
}

/// 无边框窗口的缩放把手:窗口没有系统边框,四周贴边按下即交给窗口管理器。
/// 只画命中区,不画任何可见装饰;顶边与右边让出标题栏的按钮簇。
class EgResizeHandles extends StatelessWidget {
  const EgResizeHandles({super.key});

  /// 把手厚度,与主流桌面的命中区域一致。
  static const double thickness = 8;

  @override
  Widget build(BuildContext context) {
    Widget grab(String edge, MouseCursor cursor) => MouseRegion(
          cursor: cursor,
          child: Listener(
            behavior: HitTestBehavior.opaque,
            onPointerDown: (event) {
              if (event.kind == PointerDeviceKind.touch ||
                  (event.buttons & kPrimaryMouseButton) != 0) {
                EgWindow.startResize(edge);
              }
            },
          ),
        );

    return Stack(
      children: [
        Positioned(
          left: 0,
          top: 0,
          width: thickness,
          height: thickness,
          child: grab('nw', SystemMouseCursors.resizeUpLeft),
        ),
        Positioned(
          left: 0,
          top: thickness,
          bottom: thickness,
          width: thickness,
          child: grab('w', SystemMouseCursors.resizeLeft),
        ),
        Positioned(
          left: 0,
          bottom: 0,
          width: thickness,
          height: thickness,
          child: grab('sw', SystemMouseCursors.resizeDownLeft),
        ),
        Positioned(
          left: thickness,
          right: EgTitleBar.buttonsWidth,
          top: 0,
          height: thickness,
          child: grab('n', SystemMouseCursors.resizeUp),
        ),
        Positioned(
          left: thickness,
          right: thickness,
          bottom: 0,
          height: thickness,
          child: grab('s', SystemMouseCursors.resizeDown),
        ),
        Positioned(
          right: 0,
          bottom: 0,
          width: thickness,
          height: thickness,
          child: grab('se', SystemMouseCursors.resizeDownRight),
        ),
        Positioned(
          right: 0,
          top: EgWindow.titleBarHeight,
          bottom: thickness,
          width: thickness,
          child: grab('e', SystemMouseCursors.resizeRight),
        ),
      ],
    );
  }
}

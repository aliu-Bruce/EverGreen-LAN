// EverGreen LAN 界面入口:温室外壳(侧栏/顶栏)、页面路由与引导覆盖。
import 'dart:async';

import 'package:flutter/physics.dart';
import 'package:material_ui/material_ui.dart';

import 'core/app_state.dart';
import 'core/prefs.dart';
import 'pages/home_page.dart';
import 'pages/join_page.dart';
import 'pages/onboarding.dart';
import 'pages/room_page.dart';
import 'pages/settings_page.dart';
import 'pages/chat_page.dart';
import 'theme.dart';
import 'widgets/eg.dart';
import 'widgets/fx.dart';
import 'widgets/symbols.dart';
import 'widgets/title_bar.dart';

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final app = AppState();
  app.notifier = EgWindow.notify;
  app.nativePickFile = EgWindow.pickFile;
  app.nativePickFolder = EgWindow.pickFolder;
  app.nativePickSave = EgWindow.pickSave;
  EgWindow.initNativeEvents();
  EgWindow.onTrayVisibility = app.onTrayVisibilityChanged;
  EgWindow.onFilesDropped = app.onFilesDropped;
  await app.init();
  unawaited(EgWindow.setCloseToTray(app.prefs.closeToTray));
  runApp(EgApp(app: app));
}

class EgApp extends StatelessWidget {
  final AppState app;
  const EgApp({super.key, required this.app});

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: app,
      builder: (context, _) {
        final dark = switch (app.prefs.themeMode) {
          EgThemeMode.light => false,
          EgThemeMode.dark => true,
          // MaterialApp 之上没有 MediaQuery,直接读平台侧的亮度。
          EgThemeMode.system => WidgetsBinding.instance.platformDispatcher.platformBrightness == Brightness.dark,
        };
        final appearance = app.appearance;
        final lightTokens = appearance.colorsFor(Brightness.light);
        final darkTokens = appearance.colorsFor(Brightness.dark);
        final tokens = dark ? darkTokens : lightTokens;
        return MaterialApp(
          title: 'EverGreen LAN',
          debugShowCheckedModeBanner: false,
          theme: egTheme(lightTokens),
          darkTheme: egTheme(darkTokens),
          themeMode: dark ? ThemeMode.dark : ThemeMode.light,
          // 与自定义令牌的过渡同速,系统控件与自绘控件一起完成换色。
          themeAnimationDuration: const Duration(milliseconds: 420),
          themeAnimationCurve: const Cubic(0.2, 0, 0, 1),
          builder: (context, child) => EgMotion(
            colors: tokens,
            child: AppStateScope(notifier: app, child: child ?? const SizedBox.shrink()),
          ),
          home: const Shell(),
        );
      },
    );
  }
}

enum ShellPage { home, room, chat, settings, join }

class Shell extends StatefulWidget {
  const Shell({super.key});

  @override
  State<Shell> createState() => _ShellState();
}

class _ShellState extends State<Shell> {
  ShellPage _page = ShellPage.home;
  bool _wasInRoom = false;
  String? _shownPermissionError;
  bool _callDialogOpen = false;
  String? _callDialogKey;
  bool _screenDialogOpen = false;
  String? _screenDialogKey;
  AppState? _listeningApp;

  // 状态变化时才自动跳转:刚入房→房间页,刚离房→回主页。
  // 手动点导航不受影响:空闲时也允许看房间页的空态说明。
  void _followState() {
    final app = AppState.of(context);
    if (!mounted) return;
    final nowIn = app.inRoom;
    if (nowIn && !_wasInRoom) {
      if (_page != ShellPage.room) setState(() => _page = ShellPage.room);
    } else if (!nowIn && _wasInRoom) {
      if (_page == ShellPage.room) setState(() => _page = ShellPage.home);
    }
    _wasInRoom = nowIn;
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final app = AppState.of(context);
    if (identical(_listeningApp, app)) return;
    _listeningApp?.removeListener(_onAppChanged);
    app.addListener(_onAppChanged);
    _listeningApp = app;
  }

  @override
  void dispose() {
    _listeningApp?.removeListener(_onAppChanged);
    super.dispose();
  }

  // 统一的权限错误出口:任何路径写入 permissionError 时弹一次提权框,
  // 关掉即清空标记,避免同一次失败在后续 rebuild 里重复弹。
  void _onAppChanged() {
    if (!mounted) return;
    final app = AppState.of(context);
    final message = app.permissionError;
    if (message == null) {
      _shownPermissionError = null;
    } else if (!identical(_shownPermissionError, message)) {
      _shownPermissionError = message;
      final kind = app.permissionRetryKind;
      final retry = switch (kind) {
        'create' => _goCreate,
        'join' => () => unawaited(app.retryLastJoin()),
        _ => _goCreate,
      };
      app.clearPermissionError();
      _showCoreError(context, message, onRetry: retry);
    }
    _followIncomingCall(app);
    _followIncomingScreen(app);
  }

  // 来电响铃时弹接听框(一次只弹一个,接听/拒绝由通话条状态收尾)。
  void _followIncomingCall(AppState app) {
    if (app.callPhase != 'incoming' || app.callPeerIP == null) {
      _callDialogKey = null;
      return;
    }
    final key = '${app.callPeerIP}@${app.callPeerName ?? ''}';
    if (_callDialogOpen || _callDialogKey == key) return;
    _callDialogKey = key;
    _callDialogOpen = true;
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final name = (app.callPeerName != null && app.callPeerName!.isNotEmpty)
        ? app.callPeerName!
        : app.callPeerIP!;
    unawaited(EgWindow.notify(t('call.incoming', {'name': name}), app.callPeerIP ?? ''));
    showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (dialogContext) => EgSkinDialog(
        title: t('call.incoming', {'name': name}),
        child: Row(
          children: [
            EgSeat(icon: Symbols.phone_in_talk_rounded, size: 48, iconSize: 24, fill: 1),
            const SizedBox(width: 14),
            Expanded(
              child: Text(app.callPeerIP ?? '', style: egMono(Eg.of(dialogContext).c, size: 13, color: Eg.of(dialogContext).c.muted)),
            ),
          ],
        ),
        actions: [
          EgButton(
            label: t('call.reject'),
            kind: EgBtnKind.danger,
            small: true,
            onPressed: () {
              app.respondCall(false);
              Navigator.of(dialogContext).pop();
            },
          ),
          EgButton(
            label: t('call.accept'),
            kind: EgBtnKind.primary,
            small: true,
            onPressed: () {
              app.respondCall(true);
              Navigator.of(dialogContext).pop();
            },
          ),
        ],
      ),
    ).whenComplete(() => _callDialogOpen = false);
  }

  // 屏幕查看邀请:弹一次同意框(只读查看,拒绝即不共享)。
  void _followIncomingScreen(AppState app) {
    if (app.screenState != 'incoming' || app.screenPeerIP == null) {
      _screenDialogKey = null;
      return;
    }
    final key = '${app.screenPeerIP}@${app.screenPeerName ?? ''}';
    if (_screenDialogOpen || _screenDialogKey == key) return;
    _screenDialogKey = key;
    _screenDialogOpen = true;
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final name = (app.screenPeerName != null && app.screenPeerName!.isNotEmpty)
        ? app.screenPeerName!
        : app.screenPeerIP!;
    unawaited(EgWindow.notify(t('screen.incoming', {'name': name}), app.screenPeerIP ?? ''));
    showDialog<void>(
      context: context,
      barrierDismissible: false,
      builder: (dialogContext) => EgSkinDialog(
        title: t('screen.incoming', {'name': name}),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Row(
              children: [
                EgSeat(icon: Symbols.screen_share_rounded, size: 48, iconSize: 24, fill: 1),
                const SizedBox(width: 14),
                Expanded(
                  child: Text(app.screenPeerIP ?? '', style: egMono(Eg.of(dialogContext).c, size: 13, color: Eg.of(dialogContext).c.muted)),
                ),
              ],
            ),
            const SizedBox(height: 12),
            Text(t('screen.incomingBody'), style: egText(Eg.of(dialogContext).c, size: 12.5, color: Eg.of(dialogContext).c.muted, height: 1.6)),
          ],
        ),
        actions: [
          EgButton(
            label: t('call.reject'),
            kind: EgBtnKind.danger,
            small: true,
            onPressed: () {
              app.respondScreen(false);
              Navigator.of(dialogContext).pop();
            },
          ),
          EgButton(
            label: t('call.accept'),
            kind: EgBtnKind.primary,
            small: true,
            onPressed: () {
              app.respondScreen(true);
              Navigator.of(dialogContext).pop();
            },
          ),
        ],
      ),
    ).whenComplete(() => _screenDialogOpen = false);
  }

  void _goCreate() async {
    final app = AppState.of(context);
    String? err;
    try {
      err = await app.createRoom();
    } catch (e) {
      // createRoom 之外的意外异常也必须落到界面上,不能停在“点了没反应”。
      err = e.toString();
    }
    if (!mounted) return;
    if (err == null) {
      setState(() => _page = ShellPage.room);
      // 公网探测改为手动:自动探测会向第三方 STUN 服务器发送本机公网地址,须由用户主动点击。
      return;
    }
    // 权限类错误由 AppState.permissionError 的统一弹框承接(即使已经提权);
    // 其余失败在这里当场给出原文,尤其是管理员权限下仍然建卡失败的情况。
    if (err.contains('管理员权限') || err.contains('权限被拒')) return;
    _showCoreError(context, err, onRetry: null);
  }

  void _goJoin() => setState(() => _page = ShellPage.join);

  void _showCoreError(BuildContext context, String message, {VoidCallback? onRetry}) {
    final app = AppState.of(context);
    // 核心的错误文案只在权限不足时附带这句;其余失败重启也无济于事。
    final needsAdmin = message.contains('管理员权限') || message.contains('权限被拒');
    // onRetry 为 null 表示非权限兜底错误:不显示提权按钮。
    final canRestart = onRetry != null && needsAdmin && app.canElevate && app.admin != true;
    showDialog<void>(
      context: context,
      builder: (context) => _CoreErrorDialog(
        message: message,
        canRestart: canRestart,
        onRetry: onRetry,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;
    WidgetsBinding.instance.addPostFrameCallback((_) => _followState());

    final topMode = app.prefs.navMode == EgNavMode.top;
    // 桌面三平台为无边框窗口:顶部自绘标题栏,正文整体下移一个标题栏高度。
    final framed = EgWindow.framed;
    return Scaffold(
      backgroundColor: c.bg,
      body: Stack(
        children: [
          const Positioned.fill(child: EgMist()),
          Positioned.fill(
            child: Padding(
              padding: EdgeInsets.only(top: framed ? EgWindow.titleBarHeight : 0),
              child: Column(
                children: [
                  if (topMode)
                    TopBar(page: _page, onGo: (p) {
                      if (p == ShellPage.chat) app.clearUnreadChat();
                      setState(() => _page = p);
                    }),
                  Expanded(
                    child: Row(
                      children: [
                        if (!topMode)
                          Rail(page: _page, onGo: (p) {
                            if (p == ShellPage.chat) app.clearUnreadChat();
                            setState(() => _page = p);
                          }),
                        Expanded(
                          child: SingleChildScrollView(
                            padding: const EdgeInsets.fromLTRB(42, 36, 42, 60),
                            child: Center(
                              widthFactor: 1,
                              // 高度也随内容:页面顶对齐,短内容不再飘在页面中部。
                              heightFactor: 1,
                              child: ConstrainedBox(
                                constraints: const BoxConstraints(maxWidth: 880),
                                child: _PageSwitcher(
                                  page: _page,
                                  goHome: () => setState(() => _page = ShellPage.home),
                                  onCreate: _goCreate,
                                  onJoin: _goJoin,
                                  onOpenSettings: () => setState(() => _page = ShellPage.settings),
                                ),
                              ),
                            ),
                          ),
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            ),
          ),
          // 屏幕查看悬浮面板:观看画面 / 共享中提示 / 结束原因,常驻可停。
          if (app.screenBusy || app.screenState == 'ended')
            Positioned(
              top: (framed ? EgWindow.titleBarHeight : 0) + 56,
              right: 24,
              child: _ScreenPanel(app: app),
            ),
          if (!app.prefs.onboarded) Onboarding(),
          // 核心缺失或退出:底部横幅提示
          if (app.bridgeProblem != null)
            Positioned(
              left: 0,
              right: 0,
              bottom: 0,
              child: EgErrorTerm(
                title: app.bridgeProblem!,
                body: '',
              ),
            ),
          // 标题栏压在引导层之上,窗口任何时候都能拖动;缩放把手最后盖。
          if (framed) ...[
            const Positioned(left: 0, top: 0, right: 0, child: EgTitleBar()),
            if (EgWindow.needsResizeHandles) const Positioned.fill(child: EgResizeHandles()),
          ],
        ],
      ),
    );
  }
}

// 屏幕查看悬浮面板:观看端显示最新帧,分享端常驻提醒可停,结束显示原因。
class _ScreenPanel extends StatelessWidget {
  final AppState app;
  const _ScreenPanel({required this.app});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final st = app.screenState;
    final name = (app.screenPeerName != null && app.screenPeerName!.isNotEmpty) ? app.screenPeerName! : (app.screenPeerIP ?? '');
    final ended = st == 'ended';
    final String title;
    if (ended) {
      title = (app.screenError != null && app.screenError!.isNotEmpty) ? app.screenError! : t('screen.ended');
    } else if (st == 'sharing') {
      title = t('screen.sharingYou', {'name': name});
    } else if (st == 'viewing') {
      title = t('screen.viewing', {'name': name});
    } else {
      title = t('screen.waiting');
    }
    return Container(
      width: 480,
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: c.panel,
        borderRadius: BorderRadius.circular(c.r(24)),
        boxShadow: c.bigShadow,
      ),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              EgSeat(icon: Symbols.screen_share_rounded, size: 38, iconSize: 20, fill: 1),
              const SizedBox(width: 10),
              Expanded(child: Text(title, style: egText(c, size: 13, weight: FontWeight.w600, height: 1.4))),
            ],
          ),
          if (!ended && st == 'viewing' && app.screenFrame != null) ...[
            const SizedBox(height: 12),
            ClipRRect(
              borderRadius: BorderRadius.circular(c.r(16)),
              child: Image.memory(app.screenFrame!, gaplessPlayback: true, fit: BoxFit.contain),
            ),
          ] else if (!ended && st == 'sharing') ...[
            const SizedBox(height: 8),
            Text(t('screen.sharingHint'), style: egText(c, size: 12, color: c.muted, height: 1.5)),
          ] else if (!ended) ...[
            const SizedBox(height: 8),
            Text(t('screen.waiting'), style: egText(c, size: 12, color: c.muted, height: 1.5)),
          ],
          const SizedBox(height: 12),
          Align(
            alignment: Alignment.centerRight,
            child: EgButton(
              label: ended ? t('btn.close') : t('screen.stop'),
              kind: ended ? EgBtnKind.ghost : EgBtnKind.danger,
              small: true,
              onPressed: ended ? app.clearScreenEnded : app.stopScreen,
            ),
          ),
        ],
      ),
    );
  }
}

// 核心错误弹窗:权限不足时直接给出提权入口,而不是只让用户关掉。
class _CoreErrorDialog extends StatefulWidget {
  final String message;
  final bool canRestart;
  final VoidCallback? onRetry;
  const _CoreErrorDialog({required this.message, required this.canRestart, this.onRetry});

  @override
  State<_CoreErrorDialog> createState() => _CoreErrorDialogState();
}

class _CoreErrorDialogState extends State<_CoreErrorDialog> {
  bool _busy = false;
  String? _error;

  Future<void> _restart() async {
    final app = AppState.of(context);
    setState(() {
      _busy = true;
      _error = null;
    });
    final err = await app.elevateCore();
    if (!mounted) return;
    if (err != null) {
      setState(() {
        _busy = false;
        _error = err;
      });
      return;
    }
    final retry = widget.onRetry;
    Navigator.of(context).pop();
    retry?.call(); // 核心已提权,直接重试刚才的开房动作
  }

  // 已经提权仍然失败时不再给提权入口,但保留一次原样重试。
  void _retry() {
    final retry = widget.onRetry;
    Navigator.of(context).pop();
    retry?.call();
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;
    return Dialog(
      backgroundColor: c.badDim,
      shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(c.r(14)), side: BorderSide(color: c.bad)),
      child: Container(
        width: 460,
        padding: const EdgeInsets.all(18),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            SelectableText(
              widget.message,
              style: egMono(c, size: 12.5, weight: FontWeight.w700, color: c.bad, height: 1.6),
            ),
            if (widget.canRestart) ...[
              const SizedBox(height: 10),
              Text(
                app.langs.t('set.permUserHint'),
                style: egText(c, size: 12, color: c.muted, height: 1.6),
              ),
            ],
            if (_error != null) ...[
              const SizedBox(height: 8),
              Text(_error!, style: egText(c, size: 12, color: c.bad, height: 1.5)),
            ],
            const SizedBox(height: 14),
            Align(
              alignment: Alignment.centerRight,
              child: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  EgButton(
                    label: app.langs.t('btn.close'),
                    small: true,
                    onPressed: _busy ? null : () => Navigator.of(context).pop(),
                  ),
                  if (widget.canRestart) ...[
                    const SizedBox(width: 8),
                    EgButton(
                      label: _busy ? app.langs.t('set.permRestarting') : app.langs.t('btn.restartAdmin'),
                      kind: EgBtnKind.primary,
                      small: true,
                      onPressed: _busy ? null : _restart,
                    ),
                  ] else if (widget.onRetry != null) ...[
                    const SizedBox(width: 8),
                    EgButton(
                      label: app.langs.t('btn.retry'),
                      kind: EgBtnKind.primary,
                      small: true,
                      onPressed: _busy ? null : _retry,
                    ),
                  ],
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _PageSwitcher extends StatefulWidget {
  final ShellPage page;
  final VoidCallback goHome;
  final VoidCallback onCreate;
  final VoidCallback onJoin;
  final VoidCallback? onOpenSettings;
  const _PageSwitcher({required this.page, required this.goHome, required this.onCreate, required this.onJoin, this.onOpenSettings});

  @override
  State<_PageSwitcher> createState() => _PageSwitcherState();
}

class _PageSwitcherState extends State<_PageSwitcher> with SingleTickerProviderStateMixin {
  // 切页动画由物理弹簧驱动:新页自下方升起淡入,旧页快速淡出(不演离场)。
  late final AnimationController _ctl = AnimationController(vsync: this, duration: const Duration(milliseconds: 500));
  Widget? _previous;
  late Widget _current;

  @override
  void initState() {
    super.initState();
    _current = _buildChild(widget.page);
    _ctl.value = 1;
    _ctl.addStatusListener((s) {
      if (s == AnimationStatus.completed && mounted) {
        setState(() => _previous = null);
      }
    });
  }

  @override
  void didUpdateWidget(_PageSwitcher oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.page == widget.page) return;
    _previous = _current;
    _current = _buildChild(widget.page);
    if (MediaQuery.disableAnimationsOf(context)) {
      _previous = null;
      _ctl.value = 1;
      return;
    }
    _ctl.value = 0;
    // 切页用临界阻尼(不过冲):升起不回弹,避免进页时反复晃动闪烁。
    _ctl.animateWith(
      SpringSimulation(SpringDescription.withDampingRatio(mass: 1, stiffness: 200, ratio: 1.0), 0, 1, 0),
    );
  }

  @override
  void dispose() {
    _ctl.dispose();
    super.dispose();
  }

  Widget _buildChild(ShellPage page) {
    return switch (page) {
      ShellPage.home => HomePage(
          key: const ValueKey('home'),
          go: (target) {
            switch (target) {
              case EgPageTarget.join:
                widget.onJoin();
              case EgPageTarget.create:
                widget.onCreate();
            }
          },
        ),
      ShellPage.join => JoinPage(key: const ValueKey('join'), goHome: widget.goHome),
      ShellPage.room => RoomPage(key: const ValueKey('room'), goHome: widget.goHome, onCreate: widget.onCreate, onJoin: widget.onJoin, onOpenSettings: widget.onOpenSettings),
      ShellPage.chat => const ChatPage(),
      ShellPage.settings => const SettingsPage(),
    };
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _ctl,
      builder: (context, _) {
        final t = _ctl.value.clamp(0.0, 1.0);
        final prev = _previous;
        return Stack(
          alignment: Alignment.topCenter,
          children: [
            if (prev != null && t < 1)
              Opacity(
                opacity: (1 - t).clamp(0.0, 1.0),
                child: Transform.translate(
                  offset: Offset(0, 12 * t),
                  child: IgnorePointer(child: prev),
                ),
              ),
            Opacity(
              opacity: t,
              child: Transform.translate(
                offset: Offset(0, (1 - t) * 24),
                child: Transform.scale(
                  scale: 0.985 + 0.015 * t,
                  alignment: Alignment.topCenter,
                  child: _current,
                ),
              ),
            ),
          ],
        );
      },
    );
  }
}
// 侧栏:品牌、四个导航项、状态与身份;活动项以整栏唯一的滑动点表达。
class Rail extends StatefulWidget {
  final ShellPage page;
  final ValueChanged<ShellPage> onGo;
  const Rail({super.key, required this.page, required this.onGo});

  @override
  State<Rail> createState() => _RailState();
}

class _RailState extends State<Rail> with SingleTickerProviderStateMixin {

  late final AnimationController _dotCtl =
      AnimationController(vsync: this, duration: const Duration(milliseconds: 360));
  final GlobalKey _anchor = GlobalKey();
  final Map<ShellPage, GlobalKey> _sqs = {
    for (final p in const [ShellPage.home, ShellPage.room, ShellPage.chat, ShellPage.settings])
      p: GlobalKey(),
  };
  Offset _from = Offset.zero;
  Offset _to = Offset.zero;
  bool _shown = false;
  ShellPage? _placedAt;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _place());
  }

  @override
  void didUpdateWidget(Rail oldWidget) {
    super.didUpdateWidget(oldWidget);
    WidgetsBinding.instance.addPostFrameCallback((_) => _place());
  }

  @override
  void dispose() {
    _dotCtl.dispose();
    super.dispose();
  }

  // 逐项测量占位槽位置:切页时滑动,首次与内容变化时瞬时就位。
  void _place() {
    if (!mounted) return;
    final anchorCtx = _anchor.currentContext;
    final sqCtx = _sqs[widget.page]?.currentContext;
    if (anchorCtx == null || sqCtx == null) {
      if (_shown) setState(() => _shown = false);
      return;
    }
    final anchor = anchorCtx.findRenderObject()! as RenderBox;
    final sq = sqCtx.findRenderObject()! as RenderBox;
    final p = sq.localToGlobal(Offset.zero, ancestor: anchor);
    final pos = Offset(p.dx, p.dy + sq.size.height / 2 - 2.5);
    final animate = _shown && _placedAt != widget.page && !MediaQuery.disableAnimationsOf(context);
    setState(() {
      if (animate) {
        // 从当前显示位置出发,弹簧驱动滑向新位置(打断时从当前位置续走)。
        final k = _dotCtl.value.clamp(0.0, 1.0);
        _from = Offset.lerp(_from, _to, k)!;
        _to = pos;
        _dotCtl.value = 0;
        _dotCtl.animateWith(
          SpringSimulation(SpringDescription.withDampingRatio(mass: 1, stiffness: 220, ratio: 0.85), 0, 1, 0),
        );
      } else if (!_shown || !_dotCtl.isAnimating) {
        // 首次就位,或同页布局变化:直接跟随,不打断在跑的动画。
        _from = pos;
        _to = pos;
        _dotCtl.value = 0;
      }
      _shown = true;
      _placedAt = widget.page;
    });
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;
    final t = (k) => app.langs.t(k);
    final page = widget.page;
    final onGo = widget.onGo;

    final items = <(ShellPage, IconData, String, String)>[
      (ShellPage.home, Symbols.home_rounded, t('nav.home'), ''),
      (ShellPage.room, Symbols.group_rounded, t('nav.room'), app.inRoom ? '${app.memberCount}/8' : ''),
      (ShellPage.chat, Symbols.chat_bubble_rounded, t('nav.chat'), app.unreadChat > 0 ? '${app.unreadChat}' : ''),
      (ShellPage.settings, Symbols.settings_rounded, t('nav.settings'), ''),
    ];

    return Container(
      width: 216,
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 16),
      // 透明底无边线:背景渐变贯通整窗,侧栏靠留白与药丸指示分区。
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(8, 4, 8, 18),
            child: Row(
              children: [
                Container(
                  width: 28,
                  height: 28,
                  decoration: BoxDecoration(borderRadius: BorderRadius.circular(c.r(8)), boxShadow: c.panelShadow),
                  child: const Image(image: AssetImage('assets/icon/icon.png'), fit: BoxFit.cover),
                ),
                const SizedBox(width: 10),
                Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text('EGLAN', style: egDisplay(c, size: 17, letterSpacing: 0.02, height: 1.2)),
                    Text('v0.1.0-dev', style: egMono(c, size: 10, color: c.faint)),
                  ],
                ),
              ],
            ),
          ),
          Expanded(
            child: Stack(
              key: _anchor,
              children: [
                Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    for (final (target, icon, label, cnt) in items)
                      _NavItem(
                        c: c,
                        icon: icon,
                        label: label,
                        cnt: cnt,
                        sqKey: _sqs[target],
                        active: page == target,
                        onTap: () => onGo(target),
                      ),
                  ],
                ),
                // 滑点:整栏唯一的状态点,切页时自旧项滑向新项,途中拉伸后收拢。
                AnimatedBuilder(
                  animation: _dotCtl,
                  builder: (context, _) {
                    final raw = _dotCtl.value.clamp(0.0, 1.0);
                    final s = 4 * raw * (1 - raw); // 途中拉伸的抛物线,峰值 1
                    final pos = Offset.lerp(_from, _to, raw)!;
                    return Positioned(
                      left: pos.dx,
                      top: pos.dy,
                      child: IgnorePointer(
                        child: AnimatedOpacity(
                          opacity: _shown ? 1 : 0,
                          duration: const Duration(milliseconds: 200),
                          child: Transform(
                            alignment: Alignment.center,
                            transform: Matrix4.diagonal3Values(1 - 0.2 * s, 1 + 1.4 * s, 1),
                            child: Container(
                              width: 5,
                              height: 5,
                              decoration: BoxDecoration(color: c.acc, borderRadius: BorderRadius.circular(c.r(2))),
                            ),
                          ),
                        ),
                      ),
                    );
                  },
                ),
              ],
            ),
          ),
          Container(
            padding: const EdgeInsets.fromLTRB(10, 14, 10, 4),
            decoration: BoxDecoration(border: Border(top: BorderSide(color: c.line))),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    EgLed(
                      color: switch (app.room) {
                        RoomState.idle => c.faint,
                        RoomState.joining => c.warn,
                        _ => c.acc,
                      },
                      pulse: app.room != RoomState.idle,
                    ),
                    const SizedBox(width: 8),
                    ScrambleText(
                      text: switch (app.room) {
                        RoomState.idle => t('status.idle'),
                        RoomState.joining => t('status.joining'),
                        RoomState.hosting || RoomState.joined => t('status.tun'),
                      },
                      style: egMono(c, size: 11, color: c.muted),
                    ),
                  ],
                ),
                if (app.inRoom) ...[
                  const SizedBox(height: 5),
                  ScrambleText(
                    text: '${app.selfIp ?? '—'} · MTU ${app.prefs.mtu}',
                    style: egMono(c, size: 11, color: c.faint),
                  ),
                ],
              ],
            ),
          ),
          Padding(
            padding: const EdgeInsets.fromLTRB(10, 10, 10, 2),
            child: Row(
              children: [
                Container(
                  width: 30,
                  height: 30,
                  alignment: Alignment.center,
                  decoration: BoxDecoration(color: c.accDim, borderRadius: BorderRadius.circular(c.r(9))),
                  child: Text(
                    app.prefs.name.isEmpty ? '·' : app.prefs.name[0].toUpperCase(),
                    style: egText(c, size: 12.5, weight: FontWeight.w600, color: c.acc),
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Text(
                    app.prefs.name,
                    style: egText(c, size: 12.5, weight: FontWeight.w600),
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// 侧栏导航项:悬停面板底色,活动项同样;图标在活动时染品牌绿。
// 行首保留 5px 透明占位槽(.sq),滑点由侧栏统一测量并盖在其上。
class _NavItem extends StatefulWidget {
  final EgColors c;
  final IconData icon;
  final String label;
  final String cnt;
  final bool active;
  final VoidCallback onTap;
  final Key? sqKey;
  const _NavItem({required this.c, required this.icon, required this.label, required this.cnt, required this.active, required this.onTap, this.sqKey});

  @override
  State<_NavItem> createState() => _NavItemState();
}

class _NavItemState extends State<_NavItem> {
  bool _hover = false;

  @override
  Widget build(BuildContext context) {
    final c = widget.c;
    return Padding(
      padding: const EdgeInsets.only(bottom: 2),
      child: MouseRegion(
        cursor: SystemMouseCursors.click,
        onEnter: (_) => setState(() => _hover = true),
        onExit: (_) => setState(() => _hover = false),
        child: GestureDetector(
          onTap: widget.onTap,
          child: AnimatedContainer(
            duration: const Duration(milliseconds: 160),
            padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 11),
            decoration: BoxDecoration(
              // M3 Expressive:激活项是 tonal 容器底 + 满填充图标。
              // 静止态用栏底色(不透明)而非透明:与悬停色插值时不会先变暗再变亮。
              color: widget.active ? c.accDim : (_hover ? c.panel2 : c.bg),
              borderRadius: BorderRadius.circular(c.r(20)),
            ),
            child: Row(
              children: [
                Container(
                  key: widget.sqKey,
                  width: 5,
                  height: 5,
                  margin: const EdgeInsets.only(right: 5),
                  color: Colors.transparent,
                ),
                AnimatedContainer(
                  duration: const Duration(milliseconds: 250),
                  curve: Curves.easeOutCubic,
                  transform: Matrix4.translationValues(_hover && !widget.active ? 2 : 0, 0, 0),
                  child: Icon(widget.icon, size: 20, color: widget.active ? c.acc : (c.muted), fill: widget.active ? 1 : 0, weight: 600),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Text(
                    widget.label,
                    style: egText(c, size: 13.5, color: widget.active ? c.text : c.muted, height: 1.4),
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                if (widget.cnt.isNotEmpty)
                  Container(
                    padding: const EdgeInsets.symmetric(horizontal: 7, vertical: 2),
                    decoration: BoxDecoration(color: widget.active ? c.acc : c.panel2, borderRadius: BorderRadius.circular(c.r(9))),
                    child: Text(widget.cnt, style: egMono(c, size: 10.5, color: widget.active ? c.accInk : c.muted, weight: FontWeight.w600)),
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

// 顶栏状态文案:房主名为空时不留一个孤零零的冒号。
String _connectedLabel(AppState app) {
  final room = app.hostName?.trim() ?? '';
  return room.isEmpty
      ? app.langs.t('status.connectedShort')
      : app.langs.t('status.connected', {'room': room});
}

// 顶栏导航模式:品牌 + 页签(下滑线指示) + 连接状态。
class TopBar extends StatefulWidget {
  final ShellPage page;
  final ValueChanged<ShellPage> onGo;
  const TopBar({super.key, required this.page, required this.onGo});

  @override
  State<TopBar> createState() => _TopBarState();
}

class _TopBarState extends State<TopBar> with SingleTickerProviderStateMixin {

  late final AnimationController _indCtl =
      AnimationController(vsync: this, duration: const Duration(milliseconds: 320));
  final GlobalKey _anchor = GlobalKey();
  final Map<ShellPage, GlobalKey> _tabs = {
    for (final p in const [ShellPage.home, ShellPage.room, ShellPage.chat, ShellPage.settings])
      p: GlobalKey(),
  };
  double _fromL = 0, _toL = 0, _fromW = 0, _toW = 0;
  bool _shown = false;
  ShellPage? _placedAt;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _place());
  }

  @override
  void didUpdateWidget(TopBar oldWidget) {
    super.didUpdateWidget(oldWidget);
    WidgetsBinding.instance.addPostFrameCallback((_) => _place());
  }

  @override
  void dispose() {
    _indCtl.dispose();
    super.dispose();
  }

  // 测激活页签的位置:切页时滑线移动,首次与内容变化时瞬时就位。
  void _place() {
    if (!mounted) return;
    final anchorCtx = _anchor.currentContext;
    final tabCtx = _tabs[widget.page]?.currentContext;
    if (anchorCtx == null || tabCtx == null) {
      if (_shown) setState(() => _shown = false);
      return;
    }
    final anchor = anchorCtx.findRenderObject()! as RenderBox;
    final tab = tabCtx.findRenderObject()! as RenderBox;
    final p = tab.localToGlobal(Offset.zero, ancestor: anchor);
    final l = p.dx + 15;
    final w = tab.size.width - 30;
    final animate = _shown && _placedAt != widget.page && !MediaQuery.disableAnimationsOf(context);
    setState(() {
      if (animate) {
        // 从当前显示位置出发,弹簧驱动滑向新页签。
        final k = _indCtl.value.clamp(0.0, 1.0);
        _fromL += (_toL - _fromL) * k;
        _fromW += (_toW - _fromW) * k;
        _toL = l;
        _toW = w;
        _indCtl.value = 0;
        _indCtl.animateWith(
          SpringSimulation(SpringDescription.withDampingRatio(mass: 1, stiffness: 220, ratio: 0.85), 0, 1, 0),
        );
      } else if (!_shown || !_indCtl.isAnimating) {
        // 首次就位,或同页布局变化:直接跟随,不打断在跑的动画。
        _fromL = _toL = l;
        _fromW = _toW = w;
        _indCtl.value = 0;
      }
      _shown = true;
      _placedAt = widget.page;
    });
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;
    final t = (k) => app.langs.t(k);
    final page = widget.page;
    final onGo = widget.onGo;

    final tabs = <(ShellPage, IconData, String, String)>[
      (ShellPage.home, Symbols.home_rounded, t('nav.home'), ''),
      (ShellPage.room, Symbols.group_rounded, t('nav.room'), app.inRoom ? '${app.memberCount}/8' : ''),
      (ShellPage.chat, Symbols.chat_bubble_rounded, t('nav.chat'), app.unreadChat > 0 ? '${app.unreadChat}' : ''),
      (ShellPage.settings, Symbols.settings_rounded, t('nav.settings'), ''),
    ];

    return Container(
      height: 56,
      padding: const EdgeInsets.symmetric(horizontal: 22),
      // 透明底无边线:渐变贯通,导航与内容靠留白和下滑线区分。
      child: Row(
        children: [
          Row(
            children: [
              Container(
                width: 28,
                height: 28,
                decoration: BoxDecoration(borderRadius: BorderRadius.circular(c.r(8)), boxShadow: c.panelShadow),
                child: const Image(image: AssetImage('assets/icon/icon.png'), fit: BoxFit.cover),
              ),
              const SizedBox(width: 10),
              Text('EGLAN', style: egDisplay(c, size: 15, letterSpacing: 0.02)),
            ],
          ),
          Expanded(
            child: SizedBox(
              height: double.infinity,
              child: Stack(
                key: _anchor,
                children: [
                  Center(
                    child: Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        for (final (target, icon, label, cnt) in tabs)
                          _Tab(
                            c: c,
                            icon: icon,
                            label: label,
                            cnt: cnt,
                            tabKey: _tabs[target],
                            active: page == target,
                            onTap: () => onGo(target),
                          ),
                      ],
                    ),
                  ),
                  // 下滑线:整条导航唯一的滑线,切页时自旧页签滑向新页签。
                  AnimatedBuilder(
                    animation: _indCtl,
                    builder: (context, _) {
                      final k = _indCtl.value.clamp(0.0, 1.0);
                      return Positioned(
                        left: _fromL + (_toL - _fromL) * k,
                        bottom: 0,
                        child: IgnorePointer(
                          child: AnimatedOpacity(
                            opacity: _shown ? 1 : 0,
                            duration: const Duration(milliseconds: 200),
                            child: Container(
                              height: 2,
                              width: _fromW + (_toW - _fromW) * k,
                              decoration: BoxDecoration(
                                color: c.acc,
                                borderRadius: const BorderRadius.vertical(top: Radius.circular(2)),
                              ),
                            ),
                          ),
                        ),
                      );
                    },
                  ),
                ],
              ),
            ),
          ),
          if (app.inRoom)
            Container(
              constraints: const BoxConstraints(maxWidth: 220),
              padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
              decoration: BoxDecoration(color: c.panel2, borderRadius: BorderRadius.circular(c.r(13))),
              child: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  EgLed(color: c.acc, pulse: true),
                  const SizedBox(width: 7),
                  Flexible(
                    child: Text(
                      _connectedLabel(app),
                      style: egText(c, size: 11.5, color: c.muted),
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                ],
              ),
            ),
        ],
      ),
    );
  }
}

// 顶栏页签:图标 + 标签,激活指示由整条导航唯一的滑线表达。
class _Tab extends StatefulWidget {
  final EgColors c;
  final IconData icon;
  final String label;
  final String cnt;
  final bool active;
  final VoidCallback onTap;
  final Key? tabKey;
  const _Tab({required this.c, required this.icon, required this.label, required this.cnt, required this.active, required this.onTap, this.tabKey});

  @override
  State<_Tab> createState() => _TabState();
}

class _TabState extends State<_Tab> {
  bool _hover = false;

  @override
  Widget build(BuildContext context) {
    final c = widget.c;
    return MouseRegion(
      cursor: SystemMouseCursors.click,
      onEnter: (_) => setState(() => _hover = true),
      onExit: (_) => setState(() => _hover = false),
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: widget.onTap,
        child: AnimatedContainer(
          key: widget.tabKey,
          duration: const Duration(milliseconds: 160),
          padding: const EdgeInsets.fromLTRB(15, 17, 15, 13),
          decoration: BoxDecoration(
            border: Border(bottom: BorderSide(color: Colors.transparent, width: 2)),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(widget.icon, size: 18, color: widget.active ? c.acc : (_hover ? c.text : c.muted), fill: widget.active ? 1 : 0, weight: 600),
              const SizedBox(width: 6),
              Text(widget.label, style: egText(c, size: 13.5, color: widget.active ? c.acc : (_hover ? c.text : c.muted), weight: widget.active ? FontWeight.w600 : FontWeight.w400)),
              if (widget.cnt.isNotEmpty) ...[
                const SizedBox(width: 7),
                Container(
                  padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1),
                  decoration: BoxDecoration(color: widget.active ? c.acc : c.panel2, borderRadius: BorderRadius.circular(c.r(9))),
                  child: Text(widget.cnt, style: egMono(c, size: 10.5, color: widget.active ? c.accInk : c.muted, weight: FontWeight.w600)),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}

// 首次启动引导:五步覆盖层——欢迎、改名选设备(可直接操作)、
// 管理员权限边界、其它 VPN/代理冲突提醒、创建/加入房间收尾。
import 'dart:async';
import 'dart:io';
import 'dart:ui' show ImageFilter;

import 'package:material_ui/material_ui.dart';

import '../core/app_state.dart';
import '../theme.dart';
import '../widgets/eg.dart';
import '../widgets/fx.dart';
import '../widgets/symbols.dart';

class Onboarding extends StatefulWidget {
  const Onboarding({super.key});

  @override
  State<Onboarding> createState() => _OnboardingState();
}

class _OnboardingState extends State<Onboarding> {
  static const _totalSteps = 5;
  int _step = 1;

  // 第二步的现场设置:名字输入框沿用设置页同款 EgInput + setName;
  // 设备下拉沿用设置页的 audio-devices 拉取(失败时只剩「系统默认」,仍可跳过)。
  late final TextEditingController _nameCtrl;
  List<Map<String, dynamic>> _inDevs = [];
  List<Map<String, dynamic>> _outDevs = [];

  @override
  void initState() {
    super.initState();
    final app = AppState.of(context);
    _nameCtrl = TextEditingController(text: app.prefs.name);
    WidgetsBinding.instance.addPostFrameCallback((_) => _loadDevices(app));
  }

  @override
  void dispose() {
    _nameCtrl.dispose();
    super.dispose();
  }

  Future<void> _loadDevices(AppState app) async {
    try {
      final ack = await app.bridge.request({'op': 'audio-devices'}, timeout: const Duration(seconds: 5));
      if (!mounted) return;
      setState(() {
        _inDevs = ((ack['ins'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
        _outDevs = ((ack['outs'] as List<dynamic>?) ?? []).cast<Map<String, dynamic>>();
      });
    } catch (_) {}
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;

    return OverlayScaffold(
      scrim: c.overlay,
      onTapBarrier: () => _finish(app),
      child: Container(
        width: 560,
        padding: const EdgeInsets.all(40),
        decoration: BoxDecoration(
          color: c.panel,
          border: Border.all(color: c.line2),
          borderRadius: BorderRadius.circular(c.r(32)),
          boxShadow: c.bigShadow,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            AnimatedSwitcher(
              duration: MediaQuery.disableAnimationsOf(context) ? Duration.zero : const Duration(milliseconds: 150),
              child: _buildStep(app, c, key: ValueKey(_step)),
            ),
            // 圆点:当前项拉长为胶囊
            Padding(
              padding: const EdgeInsets.symmetric(vertical: 22),
              child: Row(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  for (var i = 1; i <= _totalSteps; i++)
                    AnimatedContainer(
                      duration: const Duration(milliseconds: 250),
                      curve: Curves.easeOutCubic,
                      margin: const EdgeInsets.symmetric(horizontal: 3.5),
                      height: 7,
                      width: i == _step ? 20 : 7,
                      decoration: BoxDecoration(
                        color: i == _step ? c.acc : c.line2,
                        borderRadius: BorderRadius.circular(c.r(3.5)),
                      ),
                    ),
                ],
              ),
            ),
            Row(
              mainAxisAlignment: MainAxisAlignment.spaceBetween,
              children: [
                EgButton(
                  label: app.langs.t('btn.skip'),
                  small: true,
                  onPressed: () => _finish(app),
                ),
                EgButton(
                  label: _step == _totalSteps ? app.langs.t('btn.start') : app.langs.t('btn.next'),
                  kind: EgBtnKind.primary,
                  small: true,
                  onPressed: () {
                    if (_step == _totalSteps) {
                      _finish(app);
                    } else {
                      setState(() => _step += 1);
                    }
                  },
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }

  Widget _buildStep(AppState app, EgColors c, {required Key key}) {
    switch (_step) {
      case 1:
        return Column(
          key: key,
          children: [
            SizedBox(
              width: 150,
              height: 150,
              child: Stack(
                alignment: Alignment.center,
                children: [
                  EgShapeMorph(from: EgShapeKind.cookie9, to: EgShapeKind.clover4, size: 150, color: c.accDim),
                  Icon(Symbols.forest_rounded, size: 60, color: c.acc, fill: 1, weight: 500),
                ],
              ),
            ),
            const SizedBox(height: 18),
            Text(app.langs.t('ob.w1'), style: egDisplay(c, size: 24, letterSpacing: -0.01), textAlign: TextAlign.center),
            const SizedBox(height: 10),
            Text(app.langs.t('ob.w2'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 8),
            Text(app.langs.t('ob.w3'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
          ],
        );
      case 2:
        return Column(
          key: key,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(app.langs.t('ob.s1'), textAlign: TextAlign.center, style: egDisplay(c, size: 24, letterSpacing: -0.01)),
            const SizedBox(height: 10),
            Text(app.langs.t('ob.s2'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 18),
            Text(app.langs.t('ob.name'), style: egText(c, size: 12.5, weight: FontWeight.w600)),
            const SizedBox(height: 6),
            EgInput(controller: _nameCtrl, width: 480, maxLength: 24, center: false, onChanged: app.setName),
            if (Platform.isWindows) ...[
              const SizedBox(height: 16),
              Text(app.langs.t('call.inputDevice'), style: egText(c, size: 12.5, weight: FontWeight.w600)),
              const SizedBox(height: 6),
              EgDropdown<int>(
                items: [
                  (-1, app.langs.t('call.defaultDevice')),
                  for (final d in _inDevs) (((d['id'] as num?) ?? -1).toInt(), (d['name'] as String?) ?? ''),
                ],
                value: _inDevs.any((d) => ((d['id'] as num?) ?? -1).toInt() == app.prefs.audioInId) ? app.prefs.audioInId : -1,
                onChanged: (v) {
                  app.prefs.audioInId = v;
                  unawaited(app.prefs.save());
                  setState(() {});
                },
              ),
              const SizedBox(height: 12),
              Text(app.langs.t('call.outputDevice'), style: egText(c, size: 12.5, weight: FontWeight.w600)),
              const SizedBox(height: 6),
              EgDropdown<int>(
                items: [
                  (-1, app.langs.t('call.defaultDevice')),
                  for (final d in _outDevs) (((d['id'] as num?) ?? -1).toInt(), (d['name'] as String?) ?? ''),
                ],
                value: _outDevs.any((d) => ((d['id'] as num?) ?? -1).toInt() == app.prefs.audioOutId) ? app.prefs.audioOutId : -1,
                onChanged: (v) {
                  app.prefs.audioOutId = v;
                  unawaited(app.prefs.save());
                  setState(() {});
                },
              ),
            ] else ...[
              const SizedBox(height: 12),
              Text(app.langs.t('call.audioUnsupported'), style: egText(c, size: 12.5, color: c.muted, height: 1.5)),
            ],
            const SizedBox(height: 14),
            Text(app.langs.t('ob.d2'), style: egText(c, size: 12.5, color: c.muted, height: 1.6)),
          ],
        );
      case 3:
        return Column(
          key: key,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(app.langs.t('ob.p1'), textAlign: TextAlign.center, style: egDisplay(c, size: 24, letterSpacing: -0.01)),
            const SizedBox(height: 10),
            Text(app.langs.t('ob.p2'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 16),
            _numberedPanel(app, c, app.langs.t('ob.boundary'), const ['ob.b1', 'ob.b2', 'ob.b3']),
          ],
        );
      case 4:
        return Column(
          key: key,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(app.langs.t('ob.v1'), textAlign: TextAlign.center, style: egDisplay(c, size: 24, letterSpacing: -0.01)),
            const SizedBox(height: 10),
            Text(app.langs.t('ob.v2'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 16),
            _numberedPanel(app, c, '', const ['ob.vb1', 'ob.vb2', 'ob.vb3']),
          ],
        );
      default:
        return Column(
          key: key,
          children: [
            EgHeroIcon(icon: Symbols.check_circle_rounded, size: 96),
            const SizedBox(height: 20),
            Text(app.langs.t('ob.r1'), style: egDisplay(c, size: 24, letterSpacing: -0.01)),
            const SizedBox(height: 10),
            Text(app.langs.t('ob.r2'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 8),
            Text(app.langs.t('ob.r3'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
            const SizedBox(height: 8),
            Text(app.langs.t('ob.r4'), textAlign: TextAlign.center, style: egText(c, size: 13.5, color: c.muted, height: 1.6)),
          ],
        );
    }
  }

  // 编号清单面板:权限边界与 VPN 提醒共用(标题为空时只显示清单)。
  Widget _numberedPanel(AppState app, EgColors c, String title, List<String> keys) {
    return Container(
      padding: const EdgeInsets.all(18),
      decoration: BoxDecoration(
        color: c.panel2,
        border: Border.all(color: c.line),
        borderRadius: BorderRadius.circular(c.r(24)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (title.isNotEmpty) ...[
            Text(title, style: egText(c, size: 12.5, weight: FontWeight.w600, color: c.text)),
            const SizedBox(height: 4),
          ],
          for (final (i, key) in keys.indexed)
            Padding(
              padding: const EdgeInsets.only(top: 9),
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text('0${i + 1}', style: egMono(c, size: 11.5, color: c.acc)),
                  const SizedBox(width: 12),
                  Expanded(child: Text(app.langs.t(key), style: egText(c, size: 13, color: c.muted, height: 1.5))),
                ],
              ),
            ),
        ],
      ),
    );
  }

  void _finish(AppState app) => app.finishOnboarding();
}

// 覆盖层骨架:模糊 + 半透明底,点外部即视为跳过。
class OverlayScaffold extends StatelessWidget {
  final Color scrim;
  final Widget child;
  final VoidCallback? onTapBarrier;
  const OverlayScaffold({super.key, required this.scrim, required this.child, this.onTapBarrier});

  @override
  Widget build(BuildContext context) {
    final reduced = MediaQuery.disableAnimationsOf(context);
    return Positioned.fill(
      child: Stack(
        children: [
          MouseRegion(
            cursor: SystemMouseCursors.basic,
            child: GestureDetector(
              onTap: onTapBarrier,
              child: reduced
                  ? Container(color: scrim)
                  : BackdropFilter(
                      filter: ImageFilter.blur(sigmaX: 10, sigmaY: 10),
                      child: Container(color: scrim),
                    ),
            ),
          ),
          Center(child: child),
        ],
      ),
    );
  }
}

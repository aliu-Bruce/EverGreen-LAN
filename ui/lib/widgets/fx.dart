// 动效与小部件:克制的入场编排、真实数据用的等宽件、图标徽章。
// 原则:一切出现即淡入并上浮,次序即层级;系统开启"减少动态效果"时全部瞬时。
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../theme.dart';

// 页面入场:逐个子元素上浮淡入,60ms 递进;旧页离场不演,新页独自入。
class StaggerIn extends StatefulWidget {
  final List<Widget> children;
  final double spacing; // 子项间距:默认 0(各页面自管间距),设置页传原型的 16。
  const StaggerIn({super.key, required this.children, this.spacing = 0});

  @override
  State<StaggerIn> createState() => _StaggerInState();
}

class _StaggerInState extends State<StaggerIn> with SingleTickerProviderStateMixin {
  late final AnimationController _ctl = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 540),
  );
  bool _started = false;

  // 入场判定放在 didChangeDependencies:initState 里不可查询继承。
  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    if (MediaQuery.disableAnimationsOf(context)) {
      _ctl.value = 1;
    } else {
      _ctl.forward();
    }
  }

  @override
  void dispose() {
    _ctl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedBuilder(
      animation: _ctl,
      builder: (context, child) {
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            for (var i = 0; i < widget.children.length; i++) ...[
              if (i > 0 && widget.spacing > 0) SizedBox(height: widget.spacing),
              _StaggerChild(
                controller: _ctl,
                index: i,
                child: widget.children[i],
              ),
            ],
          ],
        );
      },
    );
  }
}

class _StaggerChild extends StatelessWidget {
  final AnimationController controller;
  final int index;
  final Widget child;
  const _StaggerChild({required this.controller, required this.index, required this.child});

  @override
  Widget build(BuildContext context) {
    final reduced = MediaQuery.disableAnimationsOf(context);
    if (reduced) return child;
    final start = (index * 0.06).clamp(0.0, 0.6);
    return AnimatedBuilder(
      animation: controller,
      builder: (context, _) {
        final raw = ((controller.value - start) / (1 - start)).clamp(0.0, 1.0);
        // 位移走 easeOutCubic,缩放走 easeOutBack:落位时有一点点弹性。
        final move = Curves.easeOutCubic.transform(raw);
        final pop = Curves.easeOutBack.transform(raw);
        return Opacity(
          opacity: move,
          child: Transform.translate(
            offset: Offset(0, (1 - move) * 18),
            child: Transform.scale(
              scale: 0.975 + 0.025 * pop,
              alignment: Alignment.topCenter,
              child: child,
            ),
          ),
        );
      },
    );
  }
}

// 三点跳动的进度指示:等宽终端行的"正在做"状态。
class HopSpinner extends StatefulWidget {
  final EgColors c;
  const HopSpinner({super.key, required this.c});

  @override
  State<HopSpinner> createState() => _HopSpinnerState();
}

class _HopSpinnerState extends State<HopSpinner> with SingleTickerProviderStateMixin {
  late final AnimationController _ctl = AnimationController(vsync: this, duration: const Duration(milliseconds: 1000));
  bool _started = false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    if (!MediaQuery.disableAnimationsOf(context)) _ctl.repeat();
  }

  @override
  void dispose() {
    _ctl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final size = MediaQuery.disableAnimationsOf(context) ? 0.0 : 6.0;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        for (var i = 0; i < 3; i++)
          AnimatedBuilder(
            animation: _ctl,
            builder: (context, _) {
              final phase = (_ctl.value - i * 0.15) % 1.0;
              final hop = phase < 0.6 ? _bounce(phase / 0.6) : 0.0;
              return Container(
                margin: const EdgeInsets.only(right: 4),
                width: 9,
                height: 9,
                transform: Matrix4.translationValues(0, -hop * size, 0),
                alignment: Alignment.center,
                decoration: BoxDecoration(color: widget.c.acc, shape: BoxShape.circle),
              );
            },
          ),
      ],
    );
  }

  // 0→1→0 的单跳曲线。
  double _bounce(double t) {
    final s = t * 2 <= 1 ? t * 2 : 2 - t * 2;
    return Curves.easeOutCubic.transform(s);
  }
}

// 状态灯:ok/warn/bad 三色;pulse 用于"活着的"连接指示。
class EgLed extends StatelessWidget {
  final Color color;
  final bool pulse;
  const EgLed({super.key, required this.color, this.pulse = false});

  @override
  Widget build(BuildContext context) {
    Widget dot = Container(width: 7, height: 7, decoration: BoxDecoration(color: color, shape: BoxShape.circle));
    if (pulse && !MediaQuery.disableAnimationsOf(context)) {
      dot = _Pulsing(child: dot);
    }
    return dot;
  }
}

class _Pulsing extends StatefulWidget {
  final Widget child;
  const _Pulsing({required this.child});

  @override
  State<_Pulsing> createState() => _PulsingState();
}

class _PulsingState extends State<_Pulsing> with SingleTickerProviderStateMixin {
  late final AnimationController _ctl = AnimationController(vsync: this, duration: const Duration(milliseconds: 2400));

  @override
  void initState() {
    super.initState();
    _ctl.repeat(reverse: true);
  }

  @override
  void dispose() {
    _ctl.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return FadeTransition(opacity: Tween(begin: 1.0, end: 0.45).animate(_ctl), child: widget.child);
  }
}

// 图标徽章:M3 Expressive 的大图标座。形状是不对称圆角的"鹅卵石",
// 同一类东西始终用同一种座形;填充由 FILL 轴控制,选中态满填充。
class EgHeroIcon extends StatelessWidget {
  final IconData icon;
  final double size;
  final Color? seatColor;
  final Color? iconColor;
  final double fill;
  const EgHeroIcon({super.key, required this.icon, this.size = 96, this.seatColor, this.iconColor, this.fill = 1});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    return Container(
      width: size,
      height: size,
      alignment: Alignment.center,
      decoration: BoxDecoration(
        color: seatColor ?? c.accDim,
        borderRadius: BorderRadius.only(
          topLeft: Radius.circular(size * 0.38),
          topRight: Radius.circular(size * 0.16),
          bottomLeft: Radius.circular(size * 0.16),
          bottomRight: Radius.circular(size * 0.38),
        ),
      ),
      child: Icon(icon, size: size * 0.56, color: iconColor ?? c.acc, fill: fill, weight: 650),
    );
  }
}

// 小图标座:行首与卡片头共用。圆角方座 + tonal 底色,不用边线分隔。
class EgSeat extends StatelessWidget {
  final IconData icon;
  final double size;
  final double iconSize;
  final Color? seatColor;
  final Color? iconColor;
  final double fill;
  const EgSeat({super.key, required this.icon, this.size = 40, this.iconSize = 20, this.seatColor, this.iconColor, this.fill = 0});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    return Container(
      width: size,
      height: size,
      alignment: Alignment.center,
      decoration: BoxDecoration(color: seatColor ?? c.accDim, borderRadius: BorderRadius.circular(size * 0.36)),
      child: Icon(icon, size: iconSize, color: iconColor ?? c.acc, fill: fill, weight: 600),
    );
  }
}

// 空态英雄卡:大图标座 + 标题 + 说明 + 可选出口。靠 tonal 底色分区,不用虚线边。
class EgEmptyHero extends StatelessWidget {
  final IconData icon;
  final String title;
  final String body;
  final Widget? footer;
  const EgEmptyHero({super.key, required this.icon, required this.title, required this.body, this.footer});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 24, vertical: 44),
      decoration: BoxDecoration(color: c.panel2, borderRadius: BorderRadius.circular(32)),
      child: Column(
        children: [
          EgHeroIcon(icon: icon),
          const SizedBox(height: 20),
          Text(title, style: egDisplay(c, size: 18)),
          const SizedBox(height: 8),
          Text(body, textAlign: TextAlign.center, style: egText(c, size: 12.5, color: c.muted, height: 1.6)),
          if (footer != null) ...[
            const SizedBox(height: 20),
            footer!,
          ],
        ],
      ),
    );
  }
}

// 房间码不完整就点连接:输入区左右抖动一次。
class ShakeController {
  late final AnimationController ctl;
  late final void Function() ensure;

  ShakeController(TickerProvider vsync, void Function() notify) {
    ctl = AnimationController(vsync: vsync, duration: const Duration(milliseconds: 400));
    ctl.addListener(notify);
    ensure = () {
      if (ctl.isAnimating) return;
      ctl.forward(from: 0);
    };
  }

  // 关键帧 (0,0)(0.2,-5)(0.4,5)(0.6,-5)(0.8,5)(1,0) 的线性插值。
  double get dx {
    final t = ctl.value;
    const ks = [0.0, 0.2, 0.4, 0.6, 0.8, 1.0];
    const vs = [0.0, -5.0, 5.0, -5.0, 5.0, 0.0];
    for (var i = 0; i < ks.length - 1; i++) {
      if (t <= ks[i + 1]) {
        final k = (t - ks[i]) / (ks[i + 1] - ks[i]);
        return vs[i] + (vs[i + 1] - vs[i]) * k;
      }
    }
    return 0;
  }
}

// 终端揭晓:文本出现或变化时,字符先在乱码里滚动,再自左向右落定。

// 终端揭晓:文本出现或变化时,字符先在乱码里滚动,再自左向右落定。
// 侧栏状态行等等宽文本专用;「减少动态效果」时直接显示最终文本。
class ScrambleText extends StatefulWidget {
  final String text;
  final TextStyle style;
  const ScrambleText({super.key, required this.text, required this.style});

  @override
  State<ScrambleText> createState() => _ScrambleTextState();
}

class _ScrambleTextState extends State<ScrambleText> with SingleTickerProviderStateMixin {
  // 十六进制与标点:等宽字体都有,乱码读起来像终端自检。
  static const _glyphs = '0123456789ABCDEF#/<>=+*';
  late final Random _rnd = Random();
  AnimationController? _ctl;
  String _target = '';

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_ctl == null) _reveal(widget.text);
  }

  @override
  void didUpdateWidget(ScrambleText oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.text != widget.text) _reveal(widget.text);
  }

  @override
  void dispose() {
    _ctl?.dispose();
    super.dispose();
  }

  void _reveal(String target) {
    _target = target;
    if (MediaQuery.disableAnimationsOf(context)) {
      _ctl?.value = 1; // 直接落定
      return;
    }
    _ctl ??= AnimationController(vsync: this, duration: const Duration(milliseconds: 520));
    _ctl!.forward(from: 0);
  }

  // t:0→1;左侧 t 比例的字符已落定,其余仍在乱码里滚动,空格保持空格。
  String _compose(double t) {
    final n = _target.length;
    final revealed = (t * n).floor();
    final buf = StringBuffer();
    for (var i = 0; i < n; i++) {
      final ch = _target[i];
      if (ch == ' ') {
        buf.write(' ');
      } else if (i < revealed) {
        buf.write(ch);
      } else {
        buf.write(_glyphs[_rnd.nextInt(_glyphs.length)]);
      }
    }
    return buf.toString();
  }

  @override
  Widget build(BuildContext context) {
    final ctl = _ctl;
    if (ctl == null) return Text(widget.text, style: widget.style);
    return AnimatedBuilder(
      animation: ctl,
      builder: (context, _) => Text(_compose(ctl.value), style: widget.style),
    );
  }
}

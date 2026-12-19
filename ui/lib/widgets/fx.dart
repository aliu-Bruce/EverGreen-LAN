// 动效与小部件:克制的入场编排、真实数据用的等宽件、图标徽章。
// 原则:一切出现即淡入并上浮,次序即层级;系统开启"减少动态效果"时全部瞬时。
import 'dart:math';

import 'package:flutter/physics.dart';
import 'package:material_ui/material_ui.dart';

import '../theme.dart';

// 页面入场:逐个子元素上浮淡入,60ms 递进;整场由一个弹簧驱动,子项层同帧建立。
// 每项各自延迟起弹簧会在真机上逐个闪(新层首帧),故保持单控制器铺满时间轴。
// 旧页离场不演,新页独自入;系统开启"减少动态效果"时全部瞬时。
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

  // 入场判定放在 didChangeDependencies:initState 里不可查继承依赖。
  // 驱动用物理弹簧(值域 0→1,允许轻微过冲给缩放回弹),不再叠定时曲线。
  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    if (MediaQuery.disableAnimationsOf(context)) {
      _ctl.value = 1;
    } else {
      _ctl.animateWith(
        SpringSimulation(SpringDescription.withDampingRatio(mass: 1, stiffness: 180, ratio: 0.85), 0, 1, 0),
      );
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
        // 透明与位移用钳后的弹簧进度;缩放直接吃弹簧原值,保留落位回弹。
        return Opacity(
          opacity: raw,
          child: Transform.translate(
            offset: Offset(0, (1 - raw) * 18),
            child: Transform.scale(
              scale: 0.975 + 0.025 * controller.value.clamp(0.0, 1.1),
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

// ---- M3 Expressive 形状库 ----
// 覆盖官方形状家族:圆、饼干形(cookie)、三叶草(clover)、花(flower)、太阳(sunny)、
// 爆发(star)、鹅卵石(pebble)、方圆(square/pill/oval/puffy)、多边形与心形、拱形。
// 以单位空间参数生成后缩放进目标尺寸;多边形类经 Chaikin 圆角化,极坐标类采样成型。
enum EgShapeKind {
  circle, cookie4, cookie6, cookie7, cookie9, cookie12,
  clover4, clover8, flower5, flower8, sunny, softBurst, burst, boom,
  pebble, puffy, square, pill, oval, diamond, triangle, pentagon, gem, heart, arch,
}

Path egShapePath(EgShapeKind kind, Size size) {
  final w = size.width, h = size.height;
  final cx = w / 2, cy = h / 2;
  final rMax = min(w, h) / 2;
  Offset pt(double angle, double r) => Offset(cx + r * cos(angle), cy + r * sin(angle));

  Path polar(double Function(double) radiusOf, {int samples = 96}) {
    final p = Path();
    for (var i = 0; i < samples; i++) {
      final a = 2 * pi * i / samples;
      final q = pt(a, radiusOf(a));
      if (i == 0) {
        p.moveTo(q.dx, q.dy);
      } else {
        p.lineTo(q.dx, q.dy);
      }
    }
    p.close();
    return p;
  }

  List<Offset> verts(int n, double start) => [
        for (var i = 0; i < n; i++) pt(start + 2 * pi * i / n, rMax),
      ];

  switch (kind) {
    case EgShapeKind.circle:
      return Path()..addOval(Rect.fromCircle(center: Offset(cx, cy), radius: rMax));
    case EgShapeKind.square:
      return Path()
        ..addRRect(RRect.fromRectAndRadius(
          Rect.fromLTWH(cx - rMax, cy - rMax, 2 * rMax, 2 * rMax),
          Radius.circular(rMax * 0.42),
        ));
    case EgShapeKind.pill:
      return Path()
        ..addRRect(RRect.fromRectAndRadius(
          Rect.fromLTWH(cx - rMax, cy - rMax, 2 * rMax, 2 * rMax),
          Radius.circular(rMax),
        ));
    case EgShapeKind.oval:
      return Path()..addOval(Rect.fromCenter(center: Offset(cx, cy), width: w * 0.84, height: h));
    case EgShapeKind.cookie4:
      return _roundedPolygon(verts(4, -pi / 2), 0.30, 2);
    case EgShapeKind.cookie6:
      return _roundedPolygon(verts(6, 0), 0.30, 2);
    case EgShapeKind.cookie7:
      return _roundedPolygon(verts(7, -pi / 2), 0.30, 2);
    case EgShapeKind.cookie9:
      return _roundedPolygon(verts(9, -pi / 2), 0.32, 2);
    case EgShapeKind.cookie12:
      return _roundedPolygon(verts(12, -pi / 2), 0.34, 2);
    case EgShapeKind.diamond:
      return _roundedPolygon(verts(4, -pi / 2), 0.10, 1);
    case EgShapeKind.triangle:
      return _roundedPolygon(verts(3, -pi / 2), 0.16, 2);
    case EgShapeKind.pentagon:
      return _roundedPolygon(verts(5, -pi / 2), 0.20, 2);
    case EgShapeKind.gem:
      return _roundedPolygon([
        Offset(cx - rMax * 0.42, cy - rMax * 0.92),
        Offset(cx + rMax * 0.42, cy - rMax * 0.92),
        Offset(cx + rMax * 0.98, cy - rMax * 0.10),
        Offset(cx, cy + rMax * 0.98),
        Offset(cx - rMax * 0.98, cy - rMax * 0.10),
      ], 0.12, 1);
    case EgShapeKind.clover4:
      return polar((a) => rMax * (0.80 + 0.20 * pow(0.5 + 0.5 * cos(4 * a), 0.8).toDouble()));
    case EgShapeKind.clover8:
      return polar((a) => rMax * (0.87 + 0.13 * pow(0.5 + 0.5 * cos(8 * a), 0.8).toDouble()));
    case EgShapeKind.flower5:
      return polar((a) => rMax * (0.70 + 0.30 * pow(0.5 + 0.5 * cos(5 * a), 0.65).toDouble()));
    case EgShapeKind.flower8:
      return polar((a) => rMax * (0.79 + 0.21 * pow(0.5 + 0.5 * cos(8 * a), 0.65).toDouble()));
    case EgShapeKind.puffy:
      return polar((a) => rMax * (0.88 + 0.12 * (0.5 + 0.5 * cos(5 * a))));
    case EgShapeKind.sunny:
      return polar((a) => rMax * (0.93 + 0.07 * sin(18 * a)));
    case EgShapeKind.softBurst:
      return polar((a) => rMax * (0.80 + 0.20 * pow(0.5 + 0.5 * cos(12 * a), 0.35).toDouble()), samples: 144);
    case EgShapeKind.burst:
      return _starPath(12, 0.80, cx, cy, rMax, -pi / 2);
    case EgShapeKind.boom:
      const factors = [1.0, 0.82, 0.95, 0.78, 1.0, 0.88, 0.74, 0.97, 0.84, 1.0, 0.8, 0.92];
      return _starPath(12, 0.80, cx, cy, rMax, -pi / 2, factors: factors);
    case EgShapeKind.pebble:
      return polar((a) => rMax * (1 + 0.05 * cos(a - 0.7) + 0.03 * cos(2 * a + 1.3)) / 1.08);
    case EgShapeKind.heart:
      final p = Path();
      p.moveTo(cx, cy + rMax * 0.88);
      p.cubicTo(cx - rMax * 1.05, cy + rMax * 0.28, cx - rMax * 0.52, cy - rMax * 0.88, cx, cy - rMax * 0.34);
      p.cubicTo(cx + rMax * 0.52, cy - rMax * 0.88, cx + rMax * 1.05, cy + rMax * 0.28, cx, cy + rMax * 0.88);
      p.close();
      return p;
    case EgShapeKind.arch:
      return Path()
        ..addRRect(RRect.fromRectAndCorners(
          Rect.fromLTWH(cx - rMax, cy - rMax, 2 * rMax, 2 * rMax),
          topLeft: Radius.circular(rMax),
          topRight: Radius.circular(rMax),
          bottomLeft: Radius.circular(rMax * 0.18),
          bottomRight: Radius.circular(rMax * 0.18),
        ));
  }
}

// 多边形圆角化:Chaikin 角切割,cut 越大越圆。
Path _roundedPolygon(List<Offset> vertsList, double cut, int iterations) {
  var pts = vertsList;
  for (var k = 0; k < iterations; k++) {
    final out = <Offset>[];
    for (var i = 0; i < pts.length; i++) {
      final a = pts[i];
      final b = pts[(i + 1) % pts.length];
      out.add(Offset.lerp(a, b, cut)!);
      out.add(Offset.lerp(a, b, 1 - cut)!);
    }
    pts = out;
  }
  final p = Path()..moveTo(pts.first.dx, pts.first.dy);
  for (var i = 1; i < pts.length; i++) {
    p.lineTo(pts[i].dx, pts[i].dy);
  }
  p.close();
  return p;
}

Path _starPath(int spikes, double inner, double cx, double cy, double rMax, double start, {List<double>? factors}) {
  final p = Path();
  final total = spikes * 2;
  for (var i = 0; i < total; i++) {
    final a = start + pi * i / spikes;
    final isTip = i.isEven;
    final f = isTip ? (factors != null ? factors[i ~/ 2] : 1.0) : inner;
    final q = Offset(cx + rMax * f * cos(a), cy + rMax * f * sin(a));
    if (i == 0) {
      p.moveTo(q.dx, q.dy);
    } else {
      p.lineTo(q.dx, q.dy);
    }
  }
  p.close();
  return p;
}

class _ShapeFillPainter extends CustomPainter {
  final EgShapeKind kind;
  final Color color;
  const _ShapeFillPainter(this.kind, this.color);

  @override
  void paint(Canvas canvas, Size size) {
    canvas.drawPath(egShapePath(kind, size), Paint()..color = color);
  }

  @override
  bool shouldRepaint(_ShapeFillPainter old) => old.kind != kind || old.color != color;
}

class _PathFillPainter extends CustomPainter {
  final Path path;
  final Color color;
  const _PathFillPainter(this.path, this.color);

  @override
  void paint(Canvas canvas, Size size) {
    canvas.drawPath(path, Paint()..color = color);
  }

  @override
  bool shouldRepaint(_PathFillPainter old) => !identical(old.path, path) || old.color != color;
}

// 形状座:给图标/内容垫一层库形状底色。
class EgShapeSeat extends StatelessWidget {
  final EgShapeKind kind;
  final double size;
  final Color color;
  final Widget child;
  const EgShapeSeat({super.key, required this.kind, required this.size, required this.color, required this.child});

  @override
  Widget build(BuildContext context) {
    return SizedBox(
      width: size,
      height: size,
      child: Stack(
        alignment: Alignment.center,
        children: [
          Positioned.fill(child: CustomPaint(painter: _ShapeFillPainter(kind, color))),
          child,
        ],
      ),
    );
  }
}

// 形状变形:两形状间往返的缓慢变形(采样点插值),用于英雄图标座的氛围层。
class EgShapeMorph extends StatefulWidget {
  final EgShapeKind from;
  final EgShapeKind to;
  final double size;
  final Color color;
  final Duration duration;
  const EgShapeMorph({
    super.key,
    required this.from,
    required this.to,
    required this.size,
    required this.color,
    this.duration = const Duration(milliseconds: 2800),
  });

  @override
  State<EgShapeMorph> createState() => _EgShapeMorphState();
}

class _EgShapeMorphState extends State<EgShapeMorph> with SingleTickerProviderStateMixin {
  late final AnimationController _ctl = AnimationController(vsync: this, duration: widget.duration)..repeat(reverse: true);
  late List<Offset> _a = _sample(widget.from);
  late List<Offset> _b = _sample(widget.to);

  static List<Offset> _sample(EgShapeKind kind) {
    final path = egShapePath(kind, const Size(100, 100));
    final metric = path.computeMetrics().first;
    const n = 72;
    final pts = <Offset>[];
    for (var i = 0; i < n; i++) {
      final tan = metric.getTangentForOffset(metric.length * i / n);
      final p = tan?.position ?? Offset.zero;
      pts.add(Offset(p.dx / 100, p.dy / 100));
    }
    return pts;
  }

  @override
  void didUpdateWidget(EgShapeMorph oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.from != widget.from) _a = _sample(widget.from);
    if (oldWidget.to != widget.to) _b = _sample(widget.to);
    if (oldWidget.duration != widget.duration) {
      _ctl.duration = widget.duration;
    }
  }

  @override
  void dispose() {
    _ctl.dispose();
    super.dispose();
  }

  Path _morphPath(double t) {
    final pts = [
      for (var i = 0; i < _a.length; i++) Offset.lerp(_a[i], _b[i], t)!,
    ];
    Offset sc(Offset o) => Offset(o.dx * widget.size, o.dy * widget.size);
    Offset mid(Offset x, Offset y) => Offset((x.dx + y.dx) / 2, (x.dy + y.dy) / 2);
    final p = Path();
    final first = sc(pts.first);
    final start = mid(sc(pts.last), first);
    p.moveTo(start.dx, start.dy);
    for (var i = 0; i < pts.length; i++) {
      final cur = sc(pts[i]);
      final nxt = sc(pts[(i + 1) % pts.length]);
      final m = mid(cur, nxt);
      p.quadraticBezierTo(cur.dx, cur.dy, m.dx, m.dy);
    }
    p.close();
    return p;
  }

  @override
  Widget build(BuildContext context) {
    if (MediaQuery.disableAnimationsOf(context)) {
      return CustomPaint(
        painter: _ShapeFillPainter(widget.to, widget.color),
        size: Size(widget.size, widget.size),
      );
    }
    return AnimatedBuilder(
      animation: _ctl,
      builder: (context, _) {
        final t = Curves.easeInOut.transform(_ctl.value);
        return CustomPaint(
          painter: _PathFillPainter(_morphPath(t), widget.color),
          size: Size(widget.size, widget.size),
        );
      },
    );
  }
}

// 图标徽章:M3 Expressive 的大图标座,底是库形状而非普通圆角矩形。
class EgHeroIcon extends StatelessWidget {
  final IconData icon;
  final double size;
  final Color? seatColor;
  final Color? iconColor;
  final double fill;
  final EgShapeKind shape;
  const EgHeroIcon({super.key, required this.icon, this.size = 96, this.seatColor, this.iconColor, this.fill = 1, this.shape = EgShapeKind.pebble});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    return EgShapeSeat(
      kind: shape,
      size: size,
      color: seatColor ?? c.accDim,
      child: Icon(icon, size: size * 0.5, color: iconColor ?? c.acc, fill: fill, weight: 650),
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
      decoration: BoxDecoration(color: seatColor ?? c.accDim, borderRadius: BorderRadius.circular((size * 0.36 * c.radiusScale).clamp(0.0, size / 2))),
      child: Icon(icon, size: iconSize, color: iconColor ?? c.acc, fill: fill, weight: 600),
    );
  }
}

// 竖条电平仪:麦克风图标旁常放一根,高度随当前电平(动画平滑跟随)。
class EgLevelBar extends StatelessWidget {
  final double level; // 0~1
  final double height;
  const EgLevelBar({super.key, required this.level, this.height = 38});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final v = level.clamp(0.0, 1.0);
    return Container(
      width: 6,
      height: height,
      decoration: BoxDecoration(color: c.line2.withValues(alpha: 0.5), borderRadius: BorderRadius.circular(99)),
      child: ClipRRect(
        borderRadius: BorderRadius.circular(99),
        child: Stack(
          children: [
            Align(
              alignment: Alignment.bottomCenter,
              child: AnimatedFractionallySizedBox(
                duration: const Duration(milliseconds: 120),
                curve: Curves.easeOutCubic,
                heightFactor: v,
                child: ColoredBox(color: v > 0.85 ? c.bad : c.acc),
              ),
            ),
          ],
        ),
      ),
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
      decoration: BoxDecoration(color: c.panel2, borderRadius: BorderRadius.circular(c.r(32))),
      child: Column(
        children: [
          EgHeroIcon(icon: icon, shape: EgShapeKind.cookie9),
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

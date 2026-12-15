// 房间页:房间码(或房主信息)、成员表、联机指南、退出。
// 主机与成员共用一页;名册由 opMembers 提供,主机行由界面自行合成。
import 'dart:async';
import 'dart:io';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../core/app_state.dart';
import '../core/invite.dart';
import '../core/qr.dart';
import '../theme.dart';
import '../widgets/eg.dart';
import '../widgets/fx.dart';
import '../widgets/qr_view.dart';
import '../widgets/symbols.dart';

class RoomPage extends StatefulWidget {
  final VoidCallback goHome;
  final VoidCallback onCreate;
  final VoidCallback onJoin;
  const RoomPage({super.key, required this.goHome, required this.onCreate, required this.onJoin});

  @override
  State<RoomPage> createState() => _RoomPageState();
}

class _RoomPageState extends State<RoomPage> {
  bool _guideOpen = false;
  bool _copied = false;
  bool _inviteCopied = false;
  Timer? _tick;
  int _tickCount = 0;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      final app = AppState.of(context);
      app.refreshMembers();
      unawaited(app.refreshLatencies());
    });
    // 每秒走时:驱动通话时长显示;每 3 秒刷一次成员延迟。
    _tick = Timer.periodic(const Duration(seconds: 1), (_) {
      if (!mounted) return;
      final app = AppState.of(context);
      _tickCount++;
      if (_tickCount % 3 == 0) {
        unawaited(app.refreshLatencies());
      }
      if (app.inCall) setState(() {});
    });
  }

  @override
  void dispose() {
    _tick?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final app = AppState.of(context);
    final c = Eg.of(context).c;

    if (!app.inRoom) {
      // 空态:页头与传输页同一语法(大标题 + 元信息),下面是一张 tonal 英雄卡:
      // 大图标示意、一句说明、创建与加入两个出口。
      return StaggerIn(
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(app.langs.t('room.h1'), style: egDisplay(c, size: 30, letterSpacing: -0.01, height: 1.2)),
              const SizedBox(width: 14),
              Padding(
                padding: const EdgeInsets.only(top: 12),
                child: Text(app.langs.t('room.notInRoom'), style: egText(c, size: 12.5, color: c.muted)),
              ),
            ],
          ),
          Padding(
            padding: const EdgeInsets.only(top: 22),
            child: EgEmptyHero(
              icon: Symbols.group_add_rounded,
              title: app.langs.t('room.emptyTitle'),
              body: app.langs.t('room.emptyBody'),
              footer: Row(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  EgButton(label: app.langs.t('home.create'), kind: EgBtnKind.primary, onPressed: widget.onCreate),
                  const SizedBox(width: 8),
                  EgButton(label: app.langs.t('home.join'), onPressed: widget.onJoin),
                ],
              ),
            ),
          ),
        ],
      );
    }

    final hosting = app.room == RoomState.hosting;
    final n = app.memberCount;

    return StaggerIn(
      children: [
        // 页头:房名(取主机名)+ 状态行 + 二维码按钮
        Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(app.hostName ?? 'EGLAN', style: egDisplay(c, size: 30, letterSpacing: -0.01, height: 1.2)),
                  const SizedBox(height: 2),
                  Text(
                    hosting ? app.langs.t('room.hostMeta', {'n': '$n'}) : app.langs.t('room.guestMeta', {'host': app.hostName ?? '—'}),
                    style: egText(c, size: 12.5, color: c.muted, height: 1.5),
                  ),
                ],
              ),
            ),
            EgButton(label: app.langs.t('btn.qr'), onPressed: () => _showQr(context, app)),
          ],
        ),

        // 通话条:呼叫中/来电/通话中/结束提示,没通话时不占位。
        _CallBar(app: app),

        // 房间码(主机)或房主信息(成员)
        if (hosting) ...[
          Padding(
            padding: const EdgeInsets.only(top: 22, bottom: 12),
            child: EgCodeBlock(
              label: app.langs.t('room.code'),
              code: app.code ?? '',
              copyLabel: _copied ? app.langs.t('btn.copied') : app.langs.t('btn.copyCode'),
              onCopy: () async {
                await Clipboard.setData(ClipboardData(text: (app.code ?? '').replaceAll(' ', '')));
                if (!mounted) return;
                setState(() => _copied = true);
                Future.delayed(const Duration(milliseconds: 1200), () {
                  if (mounted) setState(() => _copied = false);
                });
              },
            ),
          ),
          _SharePanel(
            app: app,
            copied: _inviteCopied,
            onProbe: () => app.probePublic(),
            onCopy: () => _copyInvite(app),
          ),
          const SizedBox(height: 28),
        ] else ...[
          Padding(
            padding: const EdgeInsets.only(top: 22, bottom: 8),
            child: EgPanel(
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 24, vertical: 22),
                child: Row(
                  children: [
                    Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(app.langs.t('join.peer'), style: egText(c, size: 11.5, color: c.muted, height: 1.4)),
                        const SizedBox(height: 6),
                        SelectableText(app.hostAddr, style: egMono(c, size: 20, weight: FontWeight.w700, color: c.acc, height: 1.3)),
                      ],
                    ),
                    const Spacer(),
                    EgTag(app.langs.t('log.joined', {'ip': app.selfIp ?? '—'}), color: c.muted),
                  ],
                ),
              ),
            ),
          ),
          const SizedBox(height: 28),
        ],

        Sect(title: app.langs.t('room.members'), sub: app.langs.t('room.membersOnline', {'n': '$n'})),
        _MembersTable(app: app, hosting: hosting),

        Sect(title: app.langs.t('chat.title')),
        _ChatPanel(app: app),

        // 联机指南
        Padding(
          padding: const EdgeInsets.symmetric(vertical: 28),
          child: EgPanel(
            child: Material(
              color: Colors.transparent,
              child: InkWell(
                onTap: () => setState(() => _guideOpen = !_guideOpen),
                child: Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 14),
                  child: Row(
                    children: [
                      Expanded(
                        child: MouseRegion(
                          cursor: SystemMouseCursors.click,
                          child: Text(
                            app.langs.t('room.guide'),
                            style: egText(c, size: 13.5, weight: FontWeight.w600),
                          ),
                        ),
                      ),
                      AnimatedRotation(
                        turns: _guideOpen ? 0.25 : 0,
                        duration: const Duration(milliseconds: 180),
                        child: Icon(Symbols.chevron_right_rounded, size: 20, color: c.acc, weight: 600),
                      ),
                    ],
                  ),
                ),
              ),
            ),
          ),
        ),
        if (_guideOpen) _GuideSteps(app: app),

        EgButton(
          label: app.langs.t('btn.leave'),
          kind: EgBtnKind.danger,
          onPressed: () async {
            await app.leaveRoom();
            if (context.mounted) widget.goHome();
          },
        ),
      ],
    );
  }

  String _inviteText(AppState app) {
    final peer = app.invitePeer;
    if (peer == null || app.code == null) return '';
    final code = EgInvite.normalizeCode(app.code!);
    return '${app.langs.t('invite.text', {'code': app.code})}\n${EgInvite.build(code, peer)}';
  }

  void _copyInvite(AppState app) async {
    final text = _inviteText(app);
    if (text.isEmpty) return;
    await Clipboard.setData(ClipboardData(text: text));
    if (!mounted) return;
    setState(() => _inviteCopied = true);
    Future.delayed(const Duration(milliseconds: 1200), () {
      if (mounted) setState(() => _inviteCopied = false);
    });
  }

  // 二维码内容:带 peer 的邀请链接;若地址尚未就绪则退化为纯房间码链接。
  String _qrPayload(AppState app) {
    final code = app.code == null ? '' : EgInvite.normalizeCode(app.code!);
    final peer = app.invitePeer;
    if (code.isEmpty) return '';
    return (peer == null || peer.isEmpty)
        ? 'eglan://join/$code'
        : EgInvite.build(code, peer);
  }

  Future<void> _exportQr(AppState app, String payload) async {
    final path = await app.pickSave('eglan-qr.png');
    if (path == null) return;
    final png = renderQrPng(payload);
    if (png == null) return;
    await File(path).writeAsBytes(png);
  }

  void _showQr(BuildContext context, AppState app) {
    final c = Eg.of(context).c;
    final payload = _qrPayload(app);
    final matrix = payload.isEmpty ? null : encodeQr(payload);
    showDialog<void>(
      context: context,
      builder: (context) => EgSkinDialog(
        title: app.langs.t('qr.title'),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.center,
          children: [
            Text(
              app.langs.t('qr.hint', {'room': app.hostName ?? ''}),
              style: egText(c, size: 13.5, color: c.muted, height: 1.6),
              textAlign: TextAlign.center,
            ),
            const SizedBox(height: 18),
            if (matrix != null)
              Container(
                padding: const EdgeInsets.all(12),
                decoration: BoxDecoration(
                  color: Colors.white,
                  borderRadius: BorderRadius.circular(16),
                ),
                child: EgQrView(matrix: matrix, size: 220),
              )
            else
              Text(app.langs.t('qr.unavailable'), style: egText(c, size: 13, color: c.bad)),
            const SizedBox(height: 12),
            SelectableText(app.code ?? '', style: egMono(c, size: 20, weight: FontWeight.w700, color: c.acc, letterSpacing: 2)),
            if (matrix != null) ...[
              const SizedBox(height: 4),
              SelectableText(payload, style: egMono(c, size: 10.5, color: c.faint, height: 1.4), textAlign: TextAlign.center),
            ],
          ],
        ),
        actions: [
          EgButton(label: app.langs.t('btn.close'), small: true, onPressed: () => Navigator.of(context).pop()),
          if (matrix != null) ...[
            const SizedBox(width: 8),
            EgButton(
              label: app.langs.t('qr.save'),
              small: true,
              kind: EgBtnKind.primary,
              onPressed: () => _exportQr(app, payload),
            ),
          ],
        ],
      ),
    );
  }
}

// 房主分享面板:局域网地址常驻,公网映射按需探测;邀请优先带公网地址。
class _SharePanel extends StatelessWidget {
  final AppState app;
  final bool copied;
  final VoidCallback onProbe;
  final VoidCallback onCopy;
  const _SharePanel({required this.app, required this.copied, required this.onProbe, required this.onCopy});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final t = app.langs.t;
    final publicAddr = app.publicAddr;
    final hasPeer = app.invitePeer != null;
    final mapHint = publicAddr == null
        ? t('room.needMap', {'local': app.prefs.port})
        : t('room.mapHint', {'pub': app.publicPort ?? '—', 'local': app.prefs.port});

    return EgPanel(
      child: Column(
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(20, 18, 20, 16),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(t('room.shareTitle'), style: egText(c, size: 13, weight: FontWeight.w600, height: 1.5)),
                      const SizedBox(height: 3),
                      Text(t('room.shareHint'), style: egText(c, size: 12, color: c.muted, height: 1.55)),
                    ],
                  ),
                ),
                const SizedBox(width: 14),
                EgButton(label: app.stunRunning ? t('btn.probing') : t('btn.probe'), small: true, onPressed: app.stunRunning ? null : onProbe),
                const SizedBox(width: 8),
                EgButton(
                  label: copied ? t('btn.copied') : t('btn.copyInvite'),
                  kind: EgBtnKind.primary,
                  small: true,
                  onPressed: hasPeer ? onCopy : null,
                ),
              ],
            ),
          ),
          Container(height: 1, color: c.line),
          _ShareRow(
            c: c,
            label: t('room.lan'),
            value: app.lanAddrs.isNotEmpty ? app.lanAddrs.first : '—',
            color: c.text,
          ),
          _ShareRow(
            c: c,
            label: t('room.public'),
            value: publicAddr ?? t('room.unprobed'),
            color: publicAddr == null ? c.faint : c.acc,
          ),
          Padding(
            padding: const EdgeInsets.fromLTRB(20, 0, 20, 16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (app.stunError != null)
                  Padding(
                    padding: const EdgeInsets.only(bottom: 8),
                    child: SelectableText(app.stunError!, style: egText(c, size: 11.5, color: c.bad, height: 1.5)),
                  ),
                Text(mapHint, style: egText(c, size: 11.5, color: c.faint, height: 1.5)),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _ShareRow extends StatelessWidget {
  final EgColors c;
  final String label;
  final String value;
  final Color color;
  const _ShareRow({required this.c, required this.label, required this.value, required this.color});

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(20, 10, 20, 0),
      child: Row(
        children: [
          SizedBox(width: 86, child: Text(label, style: egText(c, size: 11.5, color: c.muted, height: 1.4))),
          Expanded(
            child: SelectableText(value, style: egMono(c, size: 13, color: color, height: 1.4)),
          ),
        ],
      ),
    );
  }
}

// 成员表:第一行恒为本机;主机侧随后是各成员,成员侧是房主一行。
// 通话条:呼叫中/来电/通话中/结束提示;空闲时不占位。
class _CallBar extends StatelessWidget {
  final AppState app;
  const _CallBar({required this.app});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final phase = app.callPhase;
    if (phase == 'idle') return const SizedBox.shrink();

    final ended = phase == 'ended';
    final name = (app.callPeerName != null && app.callPeerName!.isNotEmpty)
        ? app.callPeerName!
        : (app.callPeerIP ?? '—');
    final String status;
    final IconData icon;
    switch (phase) {
      case 'outgoing':
        status = t('call.calling');
        icon = Symbols.phone_rounded;
      case 'incoming':
        status = t('call.incoming', {'name': name});
        icon = Symbols.phone_in_talk_rounded;
      case 'active':
        status = '${t('call.active')} · ${_elapsed(app.callStartedAt)}';
        icon = Symbols.phone_in_talk_rounded;
      default:
        status = _endedText(t);
        icon = Symbols.call_end_rounded;
    }

    return Padding(
      padding: const EdgeInsets.only(top: 16),
      child: EgPanel(
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 14),
          child: Row(
            children: [
              EgSeat(
                icon: icon,
                size: 44,
                iconSize: 22,
                seatColor: ended ? c.badDim : c.accDim,
                iconColor: ended ? c.bad : c.acc,
                fill: 1,
              ),
              const SizedBox(width: 14),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(name, style: egText(c, size: 14, weight: FontWeight.w600), overflow: TextOverflow.ellipsis),
                    const SizedBox(height: 2),
                    Text(status, style: egText(c, size: 12.5, color: c.muted)),
                  ],
                ),
              ),
              if (phase == 'active') ...[
                EgButton(
                  label: app.callMuted ? t('call.unmute') : t('call.mute'),
                  small: true,
                  onPressed: () => app.setCallMuted(!app.callMuted),
                ),
                const SizedBox(width: 8),
                EgButton(label: t('call.hangup'), kind: EgBtnKind.danger, small: true, onPressed: app.hangupCall),
              ] else if (phase == 'outgoing') ...[
                EgButton(label: t('call.hangup'), kind: EgBtnKind.danger, small: true, onPressed: app.hangupCall),
              ] else if (phase == 'incoming') ...[
                EgButton(label: t('call.reject'), kind: EgBtnKind.danger, small: true, onPressed: () => app.respondCall(false)),
                const SizedBox(width: 8),
                EgButton(label: t('call.accept'), kind: EgBtnKind.primary, small: true, onPressed: () => app.respondCall(true)),
              ] else if (ended) ...[
                EgButton(label: t('btn.close'), small: true, onPressed: app.clearCallEnded),
              ],
            ],
          ),
        ),
      ),
    );
  }

  String _endedText(String Function(String, [Map<String, Object?>?]) t) {
    return switch (app.callEndReason) {
      'remote' => t('call.endedRemote'),
      'rejected' => t('call.rejected'),
      'busy' => t('call.busy'),
      'timeout' => t('call.timeout'),
      'failed' => app.callError == null || app.callError!.isEmpty
          ? t('call.failed')
          : '${t('call.failed')}: ${app.callError}',
      _ => t('call.endedLocal'),
    };
  }

  String _elapsed(DateTime? start) {
    if (start == null) return '00:00';
    final d = DateTime.now().difference(start);
    final m = d.inMinutes.toString().padLeft(2, '0');
    final s = (d.inSeconds % 60).toString().padLeft(2, '0');
    return '$m:$s';
  }
}

class _MembersTable extends StatelessWidget {
  final AppState app;
  final bool hosting;
  const _MembersTable({required this.app, required this.hosting});

  Widget _latencyCell(EgColors c, int? ms) {
    final color = ms == null ? c.muted : (ms < 50 ? c.acc : (ms < 150 ? c.warn : c.bad));
    return Text(ms == null ? '—' : '$ms ms', style: egMono(c, size: 12.5, color: color));
  }

  Widget _callCell(EgColors c, String ip) {
    final t = (String k) => app.langs.t(k);
    final inThisCall = app.inCall && app.callPeerIP == ip;
    final enabled = ip.isNotEmpty && ip != (app.selfIp ?? '') && (!app.callBusy || inThisCall);
    return Align(
      alignment: Alignment.centerLeft,
      child: Tooltip(
        message: inThisCall ? t('call.hangup') : t('room.call'),
        child: MouseRegion(
          cursor: enabled ? SystemMouseCursors.click : MouseCursor.defer,
          child: GestureDetector(
            onTap: !enabled
                ? null
                : () => inThisCall ? app.hangupCall() : app.inviteCall(ip),
            child: Opacity(
              opacity: enabled ? 1 : 0.35,
              child: EgSeat(
                icon: inThisCall ? Symbols.call_end_rounded : Symbols.phone_rounded,
                size: 34,
                iconSize: 18,
                seatColor: inThisCall ? c.badDim : c.accDim,
                iconColor: inThisCall ? c.bad : c.acc,
                fill: 1,
              ),
            ),
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    final t = (k) => app.langs.t(k);

    final rows = <List<Widget>>[
      [
        Row(
          children: [
            Flexible(child: Text(app.prefs.name, style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis)),
            const SizedBox(width: 8),
            if (hosting) EgTag(t('tag.host'), color: c.warn),
            if (hosting) const SizedBox(width: 8),
            EgTag(t('tag.me')),
          ],
        ),
        Text(app.selfIp ?? '—', style: egMono(c, size: 12.5, color: c.muted)),
        Text('—', style: egMono(c, size: 12.5, color: c.muted)),
        _latencyCell(c, hosting ? null : app.latencies[app.hostAddr]),
        const SizedBox.shrink(),
      ],
    ];

    if (hosting) {
      for (final m in app.members) {
        final ip = (m['ip'] as String?) ?? '';
        rows.add([
          Text((m['name'] as String?) ?? '', style: egText(c, size: 13, weight: FontWeight.w600)),
          Text(ip.isEmpty ? '—' : ip, style: egMono(c, size: 12.5, color: c.muted)),
          Text(t('link.direct'), style: egMono(c, size: 12.5, color: c.acc)),
          _latencyCell(c, app.latencies[ip]),
          _callCell(c, ip),
        ]);
      }
    } else {
      final others = app.roster
          .where((r) => ((r['ip'] as String?) ?? '') != (app.selfIp ?? '') && ((r['ip'] as String?) ?? '').isNotEmpty)
          .toList();
      if (others.isNotEmpty) {
        for (final r in others) {
          final ip = (r['ip'] as String?) ?? '';
          rows.add([
            Text((r['name'] as String?) ?? '', style: egText(c, size: 13, weight: FontWeight.w600)),
            Text(ip, style: egMono(c, size: 12.5, color: c.muted)),
            Text(t('link.direct'), style: egMono(c, size: 12.5, color: c.acc)),
            _latencyCell(c, app.latencies[ip]),
            _callCell(c, ip),
          ]);
        }
      } else {
        rows.add([
          Text(app.hostName ?? '—', style: egText(c, size: 13, weight: FontWeight.w600)),
          Text(app.hostAddr, style: egMono(c, size: 12.5, color: c.muted)),
          Text(t('link.direct'), style: egMono(c, size: 12.5, color: c.acc)),
          _latencyCell(c, app.latencies[app.hostAddr]),
          _callCell(c, app.hostAddr),
        ]);
      }
    }

    return EgTable(
      headers: [t('th.player'), t('th.addr'), t('th.link'), t('th.ping'), t('room.call')],
      rows: rows,
      flexes: const [4, 3, 2, 2, 1],
    );
  }
}

// 聊天面板:群聊与私聊同一消息流;目标下拉选收件人(空=全部成员)。
class _ChatPanel extends StatefulWidget {
  final AppState app;
  const _ChatPanel({required this.app});

  @override
  State<_ChatPanel> createState() => _ChatPanelState();
}

class _ChatPanelState extends State<_ChatPanel> {
  final _ctrl = TextEditingController();
  String _toIP = '';

  @override
  void dispose() {
    _ctrl.dispose();
    super.dispose();
  }

  List<(String, String)> _targets(AppState app) {
    final t = (String k) => app.langs.t(k);
    final out = <(String, String)>[('', t('chat.all'))];
    void add(String ip, String name) {
      if (ip.isEmpty || ip == (app.selfIp ?? '') || out.any((e) => e.$1 == ip)) return;
      out.add((ip, name.isEmpty ? ip : name));
    }

    if (app.room == RoomState.hosting) {
      for (final m in app.members) {
        add((m['ip'] as String?) ?? '', (m['name'] as String?) ?? '');
      }
    } else {
      for (final r in app.roster) {
        add((r['ip'] as String?) ?? '', (r['name'] as String?) ?? '');
      }
      if (out.length == 1) {
        add(app.hostAddr, app.hostName ?? '');
      }
    }
    return out;
  }

  void _send(String toIP) {
    final text = _ctrl.text.trim();
    if (text.isEmpty) return;
    _ctrl.clear();
    widget.app.sendChat(toIP, text);
  }

  String _fmtTime(int ts) {
    if (ts <= 0) return '';
    final d = DateTime.fromMillisecondsSinceEpoch(ts);
    return '${d.hour.toString().padLeft(2, '0')}:${d.minute.toString().padLeft(2, '0')}';
  }

  Widget _bubble(EgColors c, AppState app, ChatMessage m) {
    final t = (String k) => app.langs.t(k);
    final mine = m.fromIP == (app.selfIp ?? '');
    final fg = mine ? c.accInk : c.text;
    final name = m.fromName.isNotEmpty ? m.fromName : app.peerLabel(m.fromIP);
    return Align(
      alignment: mine ? Alignment.centerRight : Alignment.centerLeft,
      child: Container(
        constraints: const BoxConstraints(maxWidth: 560),
        padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
        decoration: BoxDecoration(
          color: mine ? c.acc : c.panel2,
          borderRadius: BorderRadius.only(
            topLeft: const Radius.circular(18),
            topRight: const Radius.circular(18),
            bottomLeft: Radius.circular(mine ? 18 : 6),
            bottomRight: Radius.circular(mine ? 6 : 18),
          ),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                Text(name, style: egText(c, size: 11, color: fg.withValues(alpha: 0.75), weight: FontWeight.w600)),
                if (m.toIP.isNotEmpty) ...[
                  const SizedBox(width: 6),
                  Container(
                    padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1),
                    decoration: BoxDecoration(color: fg.withValues(alpha: 0.18), borderRadius: BorderRadius.circular(99)),
                    child: Text(t('chat.private'), style: egText(c, size: 10, color: fg)),
                  ),
                ],
                const SizedBox(width: 8),
                Text(_fmtTime(m.ts), style: egMono(c, size: 10.5, color: fg.withValues(alpha: 0.6))),
              ],
            ),
            const SizedBox(height: 4),
            SelectableText(m.text, style: egText(c, size: 13, color: fg, height: 1.45)),
          ],
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final app = widget.app;
    final c = Eg.of(context).c;
    final t = (String k) => app.langs.t(k);
    final targets = _targets(app);
    final effectiveTo = targets.any((e) => e.$1 == _toIP) ? _toIP : '';
    final messages = app.chatMessages;

    return EgPanel(
      child: Padding(
        padding: const EdgeInsets.all(18),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (messages.isEmpty)
              Padding(
                padding: const EdgeInsets.symmetric(vertical: 18),
                child: Center(child: Text(t('chat.empty'), style: egText(c, size: 12.5, color: c.faint))),
              )
            else
              for (final m in messages)
                Padding(
                  padding: const EdgeInsets.only(bottom: 10),
                  child: _bubble(c, app, m),
                ),
            const SizedBox(height: 6),
            Row(
              children: [
                EgDropdown<String>(
                  items: targets,
                  value: effectiveTo,
                  onChanged: (v) => setState(() => _toIP = v),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: EgInput(
                    controller: _ctrl,
                    width: 300,
                    hint: t('chat.placeholder'),
                    onSubmitted: (_) => _send(effectiveTo),
                  ),
                ),
                const SizedBox(width: 10),
                EgButton(label: t('btn.send'), kind: EgBtnKind.primary, small: true, onPressed: () => _send(effectiveTo)),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
// 联机三步:展开后逐条上浮。
class _GuideSteps extends StatelessWidget {
  final AppState app;
  const _GuideSteps({required this.app});

  @override
  Widget build(BuildContext context) {
    final c = Eg.of(context).c;
    return StaggerIn(
      children: [
        for (final (i, key) in ['guide.1', 'guide.2', 'guide.3'].indexed)
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 10),
            decoration: BoxDecoration(
              border: i > 0 ? Border(top: BorderSide(color: c.line)) : null,
            ),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text('0${i + 1}', style: egMono(c, size: 12, color: c.acc)),
                const SizedBox(width: 14),
                Expanded(
                  child: Text(
                    app.langs.t(key),
                    style: egText(c, size: 13, color: c.muted, height: 1.6),
                  ),
                ),
              ],
            ),
          ),
      ],
    );
  }
}

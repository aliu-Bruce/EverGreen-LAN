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
  final VoidCallback? onOpenSettings;
  const RoomPage({super.key, required this.goHome, required this.onCreate, required this.onJoin, this.onOpenSettings});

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
    // 每秒走时:驱动通话时长显示;每 3 秒刷成员延迟与待批准列表;频道时刷说话指示。
    _tick = Timer.periodic(const Duration(seconds: 1), (_) {
      if (!mounted) return;
      final app = AppState.of(context);
      _tickCount++;
      if (_tickCount % 3 == 0) {
        unawaited(app.refreshLatencies());
        if (app.room == RoomState.hosting && app.requireApproval) {
          unawaited(app.refreshApprovals());
        }
      }
      if (app.voiceChannel) {
        unawaited(app.refreshSpeaking());
      }
      if (app.inCall || app.voiceChannel) setState(() {});
    });
  }

  @override
  void dispose() {
    _tick?.cancel();
    super.dispose();
  }

  Future<void> _pickPlay(AppState app) async {
    final path = await app.pickFile(title: app.langs.t('music.pickFile'));
    if (path == null || !mounted) return;
    final err = await app.playMusicFile(path);
    if (err != null && mounted) {
      ScaffoldMessenger.maybeOf(context)?.showSnackBar(SnackBar(
        content: Text(err),
        behavior: SnackBarBehavior.floating,
        duration: const Duration(seconds: 3),
      ));
    }
  }

  // 全局音乐条:房主开播 / 成员申请 / 待批 / 已批 / 播放中 / 聆听中 / 已结束。
  // 音频管线目前只有 Windows 实现,其他平台不显示入口。
  Widget _musicBar(AppState app, EgColors c) {
    if (!Platform.isWindows) return const SizedBox.shrink();
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    final st = app.musicState;
    final name = (app.musicPeerName != null && app.musicPeerName!.isNotEmpty)
        ? app.musicPeerName!
        : (app.musicPeerIP ?? '');

    Widget bar(String text, List<Widget> actions) {
      return EgPanel(
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
          child: Row(
            children: [
              EgSeat(icon: Symbols.music_note_rounded, size: 38, iconSize: 20, fill: 1),
              const SizedBox(width: 12),
              Expanded(child: Text(text, style: egText(c, size: 13.5, weight: FontWeight.w600), overflow: TextOverflow.ellipsis)),
              for (final a in actions) ...[const SizedBox(width: 8), a],
            ],
          ),
        ),
      );
    }

    if (st == 'ended') {
      final text = (app.musicError != null && app.musicError!.isNotEmpty) ? app.musicError! : t('music.ended');
      return bar(text, [
        EgButton(label: t('btn.close'), small: true, onPressed: app.clearMusicEnded),
      ]);
    }
    if (st == 'requested') {
      return bar(t('music.requestedBy', {'name': name}), [
        EgButton(label: t('call.reject'), kind: EgBtnKind.danger, small: true, onPressed: () => app.respondMusicDJ(false)),
        EgButton(label: t('music.approve'), kind: EgBtnKind.primary, small: true, onPressed: () => app.respondMusicDJ(true)),
      ]);
    }
    if (st == 'broadcasting') {
      return bar(t('music.broadcasting', {'title': app.musicTitle ?? ''}), [
        EgButton(label: t('music.stop'), kind: EgBtnKind.danger, small: true, onPressed: app.stopMusic),
      ]);
    }
    if (st == 'listening') {
      return bar(t('music.listening', {'name': name}), [
        EgButton(
          label: app.musicMuted ? t('music.unmute') : t('music.mute'),
          small: true,
          onPressed: () => app.setMusicMuted(!app.musicMuted),
        ),
        EgButton(label: t('music.stop'), kind: EgBtnKind.danger, small: true, onPressed: app.stopMusic),
      ]);
    }
    if (st == 'requesting') {
      return bar(t('music.waitingApprove'), [
        EgButton(label: t('music.cancelRequest'), kind: EgBtnKind.danger, small: true, onPressed: app.stopMusic),
      ]);
    }
    if (st == 'approved') {
      return bar(t('music.approved', {'name': name}), [
        EgButton(label: t('music.cancelRequest'), small: true, onPressed: app.stopMusic),
        EgButton(label: t('music.play'), kind: EgBtnKind.primary, small: true, onPressed: () => _pickPlay(app)),
      ]);
    }
    // idle:房主直接开播,成员先申请。
    if (app.room == RoomState.hosting) {
      return bar(t('music.title'), [
        EgButton(label: t('music.play'), kind: EgBtnKind.primary, small: true, onPressed: () => _pickPlay(app)),
      ]);
    }
    return bar(t('music.title'), [
      EgButton(label: t('music.requestDJ'), small: true, onPressed: app.requestMusicDJ),
    ]);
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
        _CallBar(app: app, onOpenSettings: widget.onOpenSettings),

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

        if (hosting && app.pendingApprovals.isNotEmpty) ...[
          Sect(title: app.langs.t('room.approvals')),
          EgPanel(
            child: Padding(
              padding: const EdgeInsets.fromLTRB(20, 16, 20, 6),
              child: Column(
                children: [
                  for (final p in app.pendingApprovals)
                    Padding(
                      padding: const EdgeInsets.only(bottom: 10),
                      child: Row(
                        children: [
                          EgSeat(icon: Symbols.person_rounded, size: 36, iconSize: 18, seatColor: c.panel2, iconColor: c.muted),
                          const SizedBox(width: 10),
                          Expanded(
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Text((p['name'] as String?) ?? '', style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis),
                                Text((p['pub'] as String?) ?? '', style: egMono(c, size: 10.5, color: c.faint), overflow: TextOverflow.ellipsis),
                              ],
                            ),
                          ),
                          EgButton(
                            label: app.langs.t('call.reject'),
                            kind: EgBtnKind.danger,
                            small: true,
                            onPressed: () => app.approveJoin((p['pub'] as String?) ?? '', false),
                          ),
                          const SizedBox(width: 8),
                          EgButton(
                            label: app.langs.t('room.approve'),
                            kind: EgBtnKind.primary,
                            small: true,
                            onPressed: () => app.approveJoin((p['pub'] as String?) ?? '', true),
                          ),
                        ],
                      ),
                    ),
                ],
              ),
            ),
          ),
        ],

        Sect(title: app.langs.t('music.title')),
        _musicBar(app, c),
        const SizedBox(height: 28),
        Sect(title: app.langs.t('room.members'), sub: app.langs.t('room.membersOnline', {'n': '$n'})),
        _MembersTable(app: app, hosting: hosting),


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
                  borderRadius: BorderRadius.circular(c.r(16)),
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
          const SizedBox(height: 2),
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
          Padding(
            padding: const EdgeInsets.fromLTRB(20, 0, 20, 16),
            child: Row(
              children: [
                Expanded(child: Text(t('room.requireApproval'), style: egText(c, size: 12.5, color: c.muted))),
                EgSwitch(value: app.requireApproval, onChanged: app.setRequireApproval),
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
  final VoidCallback? onOpenSettings;
  const _CallBar({required this.app, this.onOpenSettings});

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
                Tooltip(
                  message: app.callMuted ? t('call.unmute') : t('call.mute'),
                  child: MouseRegion(
                    cursor: SystemMouseCursors.click,
                    child: GestureDetector(
                      onTap: () => app.setCallMuted(!app.callMuted),
                      child: EgSeat(
                        icon: app.callMuted ? Symbols.mic_off_rounded : Symbols.mic_rounded,
                        size: 40,
                        iconSize: 22,
                        seatColor: app.callMuted ? c.badDim : c.accDim,
                        iconColor: app.callMuted ? c.bad : c.acc,
                        fill: app.callMuted ? 0 : 1,
                      ),
                    ),
                  ),
                ),
                const SizedBox(width: 8),
                EgLevelBar(level: app.selfLevel, height: 40),
                const SizedBox(width: 8),
                EgButton(label: t('call.hangup'), kind: EgBtnKind.danger, small: true, onPressed: app.hangupCall),
                if (onOpenSettings != null) ...[
                  const SizedBox(width: 8),
                  Tooltip(
                    message: t('call.audio'),
                    child: MouseRegion(
                      cursor: SystemMouseCursors.click,
                      child: GestureDetector(
                        onTap: onOpenSettings,
                        child: EgSeat(icon: Symbols.settings_rounded, size: 40, iconSize: 20, seatColor: c.panel2, iconColor: c.muted),
                      ),
                    ),
                  ),
                ],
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

  Widget _linkCell(EgColors c, String Function(String) t, bool direct) {
    return Text(
      direct ? t('link.direct') : t('link.relay'),
      style: egMono(c, size: 12.5, color: direct ? c.acc : c.muted),
    );
  }

  static String _fmtBytes(int n) {
    if (n < 1024) return '$n B';
    if (n < 1024 * 1024) return '${(n / 1024).toStringAsFixed(1)} KB';
    if (n < 1024 * 1024 * 1024) return '${(n / (1024 * 1024)).toStringAsFixed(1)} MB';
    return '${(n / (1024 * 1024 * 1024)).toStringAsFixed(2)} GB';
  }

  // 延迟行下面附该成员的累计流量:↓ 收到(该成员收到) ↑ 发出(该成员发出)。
  Widget _latencyCell(EgColors c, int? ms, {List<int> hist = const [], int tx = 0, int rx = 0}) {
    final color = ms == null ? c.muted : (ms < 50 ? c.acc : (ms < 150 ? c.warn : c.bad));
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(ms == null ? '—' : '$ms ms', style: egMono(c, size: 12.5, color: color)),
            if (hist.length >= 2) ...[
              const SizedBox(width: 8),
              SizedBox(width: 44, height: 14, child: CustomPaint(painter: _SparkPainter(hist, color))),
            ],
          ],
        ),
        if (tx + rx > 0) ...[
          const SizedBox(height: 2),
          Text('↓${_fmtBytes(rx)} ↑${_fmtBytes(tx)}', style: egMono(c, size: 10.5, color: c.faint)),
        ],
      ],
    );
  }

  Widget _seatButton(EgColors c, String tip, IconData icon, {required bool enabled, required bool active, required VoidCallback? onTap}) {
    return Tooltip(
      message: tip,
      child: MouseRegion(
        cursor: enabled ? SystemMouseCursors.click : MouseCursor.defer,
        child: GestureDetector(
          onTap: enabled ? onTap : null,
          child: Opacity(
            opacity: enabled ? 1 : 0.35,
            child: EgSeat(
              icon: icon,
              size: 34,
              iconSize: 18,
              seatColor: active ? c.badDim : c.accDim,
              iconColor: active ? c.bad : c.acc,
              fill: 1,
            ),
          ),
        ),
      ),
    );
  }

  void _confirmKick(BuildContext context, EgColors c, String ip, String name) {
    final t = (String k, [Map<String, Object?>? vars]) => app.langs.t(k, vars);
    showDialog<void>(
      context: context,
      builder: (dialogContext) => EgSkinDialog(
        title: t('room.kickTitle'),
        child: Text(t('room.kickBody', {'name': name}), style: egText(c, size: 13, color: c.muted, height: 1.6)),
        actions: [
          EgButton(label: t('btn.close'), small: true, onPressed: () => Navigator.of(dialogContext).pop()),
          EgButton(
            label: t('room.kickOnly'),
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              app.kickMember(ip, false);
            },
          ),
          EgButton(
            label: t('room.kickRotate'),
            kind: EgBtnKind.danger,
            small: true,
            onPressed: () {
              Navigator.of(dialogContext).pop();
              app.kickMember(ip, true);
            },
          ),
        ],
      ),
    );
  }

  // 操作列:呼叫 + [房主:禁言/踢出 | 成员:拉黑];自己行无操作。
  Widget _opsCell(EgColors c, String ip, {required bool muted}) {
    final t = (String k) => app.langs.t(k);
    final inThisCall = app.inCall && app.callPeerIP == ip;
    final canAct = ip.isNotEmpty && ip != (app.selfIp ?? '');
    final name = app.peerLabel(ip);
    return Align(
      alignment: Alignment.centerLeft,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          _seatButton(
            c,
            inThisCall ? t('call.hangup') : t('room.call'),
            inThisCall ? Symbols.call_end_rounded : Symbols.phone_rounded,
            enabled: canAct && (!app.callBusy || inThisCall),
            active: inThisCall,
            onTap: () => inThisCall ? app.hangupCall() : app.inviteCall(ip),
          ),
          if (canAct) ...[
            const SizedBox(width: 6),
            // 屏幕查看(只读):目前仅 Windows 有采集实现;会话中再点一次即停止。
            _seatButton(
              c,
              Platform.isWindows ? t('room.shareScreen') : t('screen.unsupported'),
              Symbols.screen_share_rounded,
              enabled: canAct && Platform.isWindows && (!app.screenBusy || app.screenPeerIP == ip),
              active: app.screenBusy && app.screenPeerIP == ip,
              onTap: () => (app.screenBusy && app.screenPeerIP == ip) ? app.stopScreen() : app.inviteScreen(ip),
            ),
          ],
          if (canAct && hosting) ...[
            const SizedBox(width: 6),
            _seatButton(
              c,
              muted ? t('room.unmute') : t('room.mute'),
              Symbols.mic_off_rounded,
              enabled: true,
              active: muted,
              onTap: () => app.setMemberMuted(ip, !muted),
            ),
            const SizedBox(width: 6),
            Builder(
              builder: (context) => _seatButton(
                c,
                t('room.kick'),
                Symbols.person_remove_rounded,
                enabled: true,
                active: false,
                onTap: () => _confirmKick(context, c, ip, name),
              ),
            ),
          ] else if (canAct) ...[
            const SizedBox(width: 6),
            _seatButton(
              c,
              app.isBlocked(ip) ? t('room.unblock') : t('room.block'),
              Symbols.block_rounded,
              enabled: true,
              active: app.isBlocked(ip),
              onTap: () => app.toggleBlock(ip),
            ),
          ],
        ],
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
            EgSeat(icon: Symbols.person_rounded, size: 36, iconSize: 18, seatColor: c.accDim, iconColor: c.acc, fill: 1),
            const SizedBox(width: 10),
            Flexible(child: Text(app.prefs.name, style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis)),
            const SizedBox(width: 8),
            if (hosting) EgTag(t('tag.host'), color: c.warn),
            if (hosting) const SizedBox(width: 8),
            EgTag(t('tag.me')),
          ],
        ),
        Text(app.selfIp ?? '—', style: egMono(c, size: 12.5, color: c.muted)),
        Text('—', style: egMono(c, size: 12.5, color: c.muted)),
        _latencyCell(c, hosting ? null : app.latencies[app.hostAddr], hist: app.latencyHistory[app.hostAddr] ?? const []),
        const SizedBox.shrink(),
      ],
    ];

    if (hosting) {
      for (final m in app.members) {
        final ip = (m['ip'] as String?) ?? '';
        rows.add([
          Row(children: [EgSeat(icon: Symbols.person_rounded, size: 36, iconSize: 18, seatColor: c.panel2, iconColor: (app.voiceLevels[ip] ?? 0) > 0.05 ? c.acc : c.muted, fill: app.voiceLevels[ip] ?? 0), const SizedBox(width: 10), Flexible(child: Text((m['name'] as String?) ?? '', style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis))]),
          Text(ip.isEmpty ? '—' : ip, style: egMono(c, size: 12.5, color: c.muted)),
          _linkCell(c, t, m['direct'] == true),
          _latencyCell(c, app.latencies[ip], hist: app.latencyHistory[ip] ?? const [],
              tx: (m['tx'] as num?)?.toInt() ?? 0, rx: (m['rx'] as num?)?.toInt() ?? 0),
          _opsCell(c, ip, muted: m['muted'] == true),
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
            Row(children: [EgSeat(icon: Symbols.person_rounded, size: 36, iconSize: 18, seatColor: c.panel2, iconColor: (app.voiceLevels[ip] ?? 0) > 0.05 ? c.acc : c.muted, fill: app.voiceLevels[ip] ?? 0), const SizedBox(width: 10), Flexible(child: Text((r['name'] as String?) ?? '', style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis))]),
            Text(ip, style: egMono(c, size: 12.5, color: c.muted)),
            _linkCell(c, t, r['direct'] == true),
            _latencyCell(c, app.latencies[ip], hist: app.latencyHistory[ip] ?? const []),
            _opsCell(c, ip, muted: r['muted'] == true),
          ]);
        }
      } else {
        Map<String, dynamic>? hostInfo;
        for (final mm in app.members) {
          if ((mm['ip'] as String?) == app.hostAddr) {
            hostInfo = mm;
            break;
          }
        }
        rows.add([
          Row(children: [EgSeat(icon: Symbols.person_rounded, size: 36, iconSize: 18, seatColor: c.accDim, iconColor: c.acc, fill: 1), const SizedBox(width: 10), Flexible(child: Text(app.hostName ?? '—', style: egText(c, size: 13, weight: FontWeight.w600), overflow: TextOverflow.ellipsis))]),
          Text(app.hostAddr, style: egMono(c, size: 12.5, color: c.muted)),
          _linkCell(c, t, hostInfo?['direct'] != false),
          _latencyCell(c, app.latencies[app.hostAddr], hist: app.latencyHistory[app.hostAddr] ?? const [],
              tx: (hostInfo?['tx'] as num?)?.toInt() ?? 0, rx: (hostInfo?['rx'] as num?)?.toInt() ?? 0),
          _opsCell(c, app.hostAddr, muted: false),
        ]);
      }
    }

    return EgTable(
      headers: [t('th.player'), t('th.addr'), t('th.link'), t('th.ping'), t('room.ops')],
      rows: rows,
      flexes: const [4, 3, 2, 2, 2],
    );
  }
}
// 延迟火花线:最近若干次往返时延的折线(44x14)。
class _SparkPainter extends CustomPainter {
  final List<int> values;
  final Color color;
  const _SparkPainter(this.values, this.color);

  @override
  void paint(Canvas canvas, Size size) {
    if (values.length < 2) return;
    var lo = values.first, hi = values.first;
    for (final v in values) {
      if (v < lo) lo = v;
      if (v > hi) hi = v;
    }
    final path = Path();
    for (var i = 0; i < values.length; i++) {
      final x = size.width * i / (values.length - 1);
      final t = hi == lo ? 0.5 : (values[i] - lo) / (hi - lo);
      final y = size.height - 2 - t * (size.height - 4);
      if (i == 0) {
        path.moveTo(x, y);
      } else {
        path.lineTo(x, y);
      }
    }
    canvas.drawPath(
      path,
      Paint()
        ..color = color
        ..style = PaintingStyle.stroke
        ..strokeWidth = 1.5
        ..strokeJoin = StrokeJoin.round,
    );
  }

  @override
  bool shouldRepaint(_SparkPainter old) => old.values != values || old.color != color;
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

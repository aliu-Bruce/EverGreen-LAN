// 聊天消息应用与通话状态机(界面侧):去重、结束原因保留、清零。
import 'package:flutter_test/flutter_test.dart';

import 'package:eglan_ui/core/app_state.dart';

void main() {
  test('聊天消息按 id+发送方去重', () {
    final app = AppState();
    final msg = <String, dynamic>{
      'id': 'abc',
      'from': '10.66.7.2',
      'peerName': 'Player-x',
      'to': '',
      'text': '你好',
      'ts': 123,
    };
    app.applyChatMessage(msg);
    app.applyChatMessage(msg);
    expect(app.chatMessages.length, 1);
    expect(app.chatMessages.single.text, '你好');
    // 同 id 但不同发送方视为两条。
    app.applyChatMessage({...msg, 'from': '10.66.7.3'});
    expect(app.chatMessages.length, 2);
  });

  test('通话状态:进入/结束保留原因,清零复位', () {
    final app = AppState();
    app.applyCallState({'state': 'incoming', 'peer': '10.66.7.2', 'peerName': 'Player-x'});
    expect(app.callPhase, 'incoming');
    expect(app.callBusy, isTrue);
    app.applyCallState({'state': 'active', 'peer': '10.66.7.2'});
    expect(app.inCall, isTrue);
    expect(app.callStartedAt, isNotNull);
    app.applyCallState({'state': 'ended', 'peer': '10.66.7.2', 'reason': 'remote'});
    expect(app.callPhase, 'ended');
    expect(app.callEndReason, 'remote');
    expect(app.callPeerIP, '10.66.7.2'); // 结束提示还要显示对端
    app.clearCallEnded();
    expect(app.callPhase, 'idle');
    expect(app.callPeerIP, isNull);
  });
}

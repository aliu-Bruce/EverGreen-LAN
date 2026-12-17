// DPAPI 本地保护往返:保护后能还原,且密文不含明文。
import 'package:flutter_test/flutter_test.dart';

import 'package:eglan_ui/core/dpapi.dart';

void main() {
  test('dpapi 往返还原且不含明文', () {
    final plain = 'K7Q2-M9XD-房间码';
    final stored = dpapiProtect(plain);
    expect(stored, isNot(contains(plain)));
    expect(dpapiUnprotect(stored), plain);
    expect(dpapiUnprotect(''), '');
    expect(dpapiUnprotect('dpapi:!!!notbase64'), '');
  });
}

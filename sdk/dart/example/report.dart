// Runs into an error and tells the crashjar server at the address given: what
// the server's own tests run to see a Dart program's report arrive.
import 'package:crashjar/crashjar.dart';

Future<void> main(List<String> args) async {
  final crashjar = Crashjar(Uri.parse(args.single), source: 'example', platform: 'linux', version: '1.2.3', build: 'abc1234');
  try {
    checkout(basket: 0);
  } on StateError catch (error, stack) {
    for (var i = 0; i < 3; i++) {
      crashjar.report(error, stack, place: 'checkout: paying');
    }
  }
  await crashjar.close();
}

void checkout({required int basket}) {
  if (basket == 0) throw StateError('The basket is empty\nwith a second line that stays home');
}

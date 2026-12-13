// Reports a hang with structured diagnostic context to the kaput server at the
// address given: exercised by the server's e2e tests.
import 'package:kaput/kaput.dart';

Future<void> main(List<String> args) async {
  final kaput = Kaput(Uri.parse(args.single), source: 'example', platform: 'web', version: '1.2.3', build: 'abc1234');
  kaput.report(
    'Timer advancing with no decoded audio',
    StackTrace.current,
    kind: Kind.hang,
    type: 'PlaybackSilent',
    place: 'sound: Playback silent',
    context: {'reason': 'audio_silent', 'audio': {'readyState': 4, 'decodedBytesDelta': 0}},
  );
  await kaput.close();
}

import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/settings/phone_model.dart';

void main() {
  group('resolveIosPhoneModel', () {
    test('maps iPhone19,4 to iPhone Duo even when plugin returns Unknown device', () {
      expect(
        resolveIosPhoneModel(
          machine: 'iPhone19,4',
          modelName: 'Unknown device',
          model: 'iPhone',
        ),
        'iPhone Duo',
      );
    });

    test('maps newer iPad identifiers missing from device_info_plus', () {
      expect(
        resolveIosPhoneModel(
          machine: 'iPad15,3',
          modelName: 'Unknown device',
          model: 'iPad',
        ),
        'iPad Air 11-inch (M3)',
      );
      expect(
        resolveIosPhoneModel(
          machine: 'iPad16,1',
          modelName: 'Unknown device',
          model: 'iPad',
        ),
        'iPad mini (A17 Pro)',
      );
    });

    test('uses plugin modelName when known', () {
      expect(
        resolveIosPhoneModel(
          machine: 'iPhone13,3',
          modelName: 'iPhone 12 Pro',
          model: 'iPhone',
        ),
        'iPhone 12 Pro',
      );
    });

    test('falls back to machine identifier instead of Unknown device', () {
      expect(
        resolveIosPhoneModel(
          machine: 'iPhone20,1',
          modelName: 'Unknown device',
          model: 'iPhone',
        ),
        'iPhone20,1',
      );
    });

    test('falls back to model when machine is simulator arch or empty', () {
      expect(
        resolveIosPhoneModel(
          machine: 'arm64',
          modelName: 'Unknown device',
          model: 'iPhone',
        ),
        'iPhone',
      );
      expect(
        resolveIosPhoneModel(
          machine: '',
          modelName: 'Unknown device',
          model: 'iPad',
        ),
        'iPad',
      );
    });
  });
}

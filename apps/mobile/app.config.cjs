// AMADEUS_DENEME=1 builds the design trial (deneme/) as an app of its own, beside the real one.
module.exports = ({ config }) => process.env.AMADEUS_DENEME !== '1' ? config : {
  ...config,
  name: 'Amadeus Deneme', slug: 'amadeus-deneme', scheme: 'amadeus-deneme', userInterfaceStyle: 'automatic',
  ios: { supportsTablet: false, bundleIdentifier: 'app.amadeus.mobile.deneme' },
  android: { ...config.android, package: 'app.amadeus.mobile.deneme' },
  plugins: ['expo-font', './plugins/with-scene.cjs'],
};

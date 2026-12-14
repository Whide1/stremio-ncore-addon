// openapi-typescript prints its output with the TypeScript compiler API, which
// TypeScript 7 (the project's compiler) no longer ships. Give it its own
// TypeScript 5 instead of the project's. This has to be a hook: typescript is a
// peer dependency of openapi-typescript, and pnpm `overrides` and
// `packageExtensions` do not change how a peer resolves (it still gets 7).
module.exports = {
  hooks: {
    readPackage(pkg) {
      if (pkg.name === 'openapi-typescript') {
        delete pkg.peerDependencies?.typescript;
        pkg.dependencies = { ...pkg.dependencies, typescript: '5.9.3' };
      }
      return pkg;
    },
  },
};

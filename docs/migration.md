# Package migration

The released `provenance.Flux` types and `target.NewFlux` / `NewFluxRemote` constructors remain available as deprecated aliases and wrappers. Use `target/flux.Objects`, `NewResolver` and `NewRemoteResolver` for new callers. Resolved targets populate both `Controller` and the deprecated `Kustomization` field during the overlap release.

`layout.NewCluster` retains its released signature. Resolve the Organization through `flux.Resolver` and call `layout.NewClusterForTarget` to use the target whose inventory was checked. The legacy constructor accepts caller-supplied Flux objects and cannot establish that inventory check itself.

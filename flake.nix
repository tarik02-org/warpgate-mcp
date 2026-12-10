{
  description = "Warpgate MCP";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { nixpkgs, ... }:
    let
      forAllSystems = nixpkgs.lib.genAttrs [ "x86_64-linux" "aarch64-linux" ];
    in
    {
      packages = forAllSystems (system:
        let
          pkgs = import nixpkgs { inherit system; };
          warpgate-mcp = pkgs.buildGoModule rec {
            pname = "warpgate-mcp";
            version = "0.0.0"; # x-release-please-version
            src = pkgs.lib.cleanSourceWith {
              src = ./.;
              filter = path: type:
                pkgs.lib.cleanSourceFilter path type
                && builtins.baseNameOf path != "result";
            };
            vendorHash = "sha256-8skOwdqEYcJZ7rbkcdzopRKjWliQsZbhSWFppXYq6rI=";
            env.CGO_ENABLED = "0";
            ldflags = [ "-s" "-w" "-X main.version=${version}" ];
          };
        in
        {
          inherit warpgate-mcp;
          default = warpgate-mcp;
          image = pkgs.dockerTools.buildLayeredImage {
            name = "warpgate-mcp";
            tag = "dev";
            contents = [ pkgs.cacert ];
            config = {
              Entrypoint = [ "${warpgate-mcp}/bin/warpgate-mcp" ];
              User = "65532:65532";
              ExposedPorts."8080/tcp" = { };
            };
          };
        });

      devShells = forAllSystems (system:
        let
          pkgs = import nixpkgs { inherit system; };
        in
        {
          default = pkgs.mkShell {
            packages = [ pkgs.go pkgs.golangci-lint pkgs.age ];
            env.CGO_ENABLED = "0";
          };
        });
    };
}

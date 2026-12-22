{
  description = "Development environment and build flake for triage-agent";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs {
          inherit system;
          config.allowUnfree = true;
        };
      in
      {
        devShells.default = pkgs.mkShell {
          name = "triage-agent-shell";

          buildInputs = with pkgs; [
            go
            gopls
            golangci-lint
            podman
            podman-compose
            minikube
            kubectl
            kubernetes-helm
            k9s
            curl
            jq
            httpie
          ];

          shellHook = ''
            echo "Go:      $(go version)"
            echo "Kubectl: $(kubectl version --client -o yaml 2>/dev/null | grep gitVersion | head -n 1 || echo 'Installed')"
          '';
        };

        packages.default = pkgs.buildGoModule {
          pname = "triage-agent";
          version = "1.0.0";
          src = ./.;

          # Update this hash once go.mod / go.sum includes external dependencies.
          vendorHash = null;
        };
      }
    );
}

{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

    flake-parts = {
      url = "github:hercules-ci/flake-parts";
      inputs.nixpkgs-lib.follows = "nixpkgs";
    };
  };

  outputs =
    inputs@{ flake-parts, ... }:
    flake-parts.lib.mkFlake { inherit inputs; } {
      systems = [
        "aarch64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];

      perSystem =
        { pkgs, ... }:
        {
          devShells.default = pkgs.mkShell {
            packages = with pkgs; [
              cargo
              clippy
              rust-analyzer
              rustc
              rustfmt

              go
              golangci-lint
              gopls
              gotools

              just
              nixfmt
              treefmt

              # Programs Jeeves runs
              flac
              lame

              # Checks ReplayGain values in tests
              rsgain

              # Checks written tags against TagLib in tests
              (python3.withPackages (ps: [
                # One of its tests, of a feature Jeeves doesn't use, fails
                # with the current TagLib.
                (ps.pytaglib.overridePythonAttrs {
                  disabledTests = [ "test_read_mp3_picture_compressed" ];
                })
              ]))
            ];
          };
        };
    };
}

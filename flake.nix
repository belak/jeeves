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
        { lib, pkgs, ... }:
        let
          # Programs Jeeves runs
          programs = with pkgs; [
            flac
            kepubify
            lame
            rsgain
          ];

          jeeves = pkgs.buildGoModule {
            pname = "jeeves";
            version = "0.0.1-dev";
            src = ./.;
            vendorHash = "sha256-Kg2cTyCOLcamNbfyG2tnV6tXuezfrGI60OXqodjCjx8=";
            subPackages = [ "cmd/jeeves" ];
            env.CGO_ENABLED = 0;
            nativeBuildInputs = [ pkgs.makeWrapper ];
            postInstall = ''
              wrapProgram $out/bin/jeeves \
                --prefix PATH : ${lib.makeBinPath programs}
            '';
            meta.mainProgram = "jeeves";
          };
        in
        {
          packages = {
            default = jeeves;
            inherit jeeves;
          };

          devShells.default = pkgs.mkShell {
            packages =
              with pkgs;
              [
                go
                golangci-lint
                gopls
                gotools

                just
                nixfmt
                treefmt

                # Checks written tags against TagLib in tests
                (python3.withPackages (ps: [
                  # One of its tests, of a feature Jeeves doesn't use, fails
                  # with the current TagLib.
                  (ps.pytaglib.overridePythonAttrs {
                    disabledTests = [ "test_read_mp3_picture_compressed" ];
                  })
                ]))
              ]
              ++ programs;
          };
        };
    };
}

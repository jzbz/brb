{
  description = "Independent, mountable, encrypted Blu-ray backup discs";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});

      version = builtins.head (builtins.match ".*\nVERSION=\"([^\"]+)\".*" (builtins.readFile ./brb.sh));

      mkBrb =
        pkgs:
        let
          inherit (pkgs) lib;
        in
        pkgs.buildGoModule {
          pname = "brb";
          inherit version;

          src = self;

          modRoot = "go";
          vendorHash = "sha256-kDudHPQzQDrPugGcR1ibor3LmbGJH5Y88SoqASchw4E=";

          env.CGO_ENABLED = 0;

          nativeBuildInputs = [ pkgs.makeWrapper ];

          # For patchShebangs on brb.sh.
          buildInputs = [ pkgs.bashNonInteractive ];

          nativeCheckInputs = with pkgs; [
            par2cmdline
            squashfsTools
            xorriso
          ];

          checkFlags =
            let
              # The build sandbox maps / and /proc to the overflow uid, not root.
              skippedTests = [
                "TestFileOwnerReadsTheUid"
                "TestSecureDirRefusesForeignDirectoryBeforeChmod"
              ];
            in
            [ "-skip=^${lib.concatStringsSep "$|^" skippedTests}$" ];

          postInstall = ''
            wrapProgram $out/bin/brb \
              --prefix PATH : ${
                lib.makeBinPath (
                  with pkgs;
                  [
                    par2cmdline
                    squashfsTools
                    xorriso
                  ]
                )
              }

            # brb.sh names itself after $0, which a makeWrapper wrapper would turn
            # into .brb.sh-wrapped, so its tools are put on PATH inside the script.
            install -Dm755 $src/brb.sh $out/bin/brb.sh
            sed -i '2i export PATH="${
              lib.makeBinPath (
                with pkgs;
                [
                  age
                  coreutils
                  findutils
                  gawk
                  gnugrep
                  gnused
                  gzip
                  par2cmdline
                  squashfsTools
                ]
              )
            }''${PATH:+:$PATH}"' $out/bin/brb.sh
          '';

          nativeInstallCheckInputs = [ pkgs.versionCheckHook ];
          versionCheckProgramArg = "version";
          doInstallCheck = true;

          meta = {
            description = "Independent, mountable, encrypted Blu-ray backup discs";
            homepage = "https://brb.plus/";
            license = lib.licenses.mit;
            mainProgram = "brb";
            platforms = lib.platforms.linux;
          };
        };
    in
    {
      packages = forAllSystems (pkgs: rec {
        brb = mkBrb pkgs;
        default = brb;
      });

      overlays.default = final: _prev: {
        brb = mkBrb final;
      };

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            age
            go
            par2cmdline
            shellcheck
            squashfsTools
            xorriso
          ];
        };
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}

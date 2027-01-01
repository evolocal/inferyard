"""Windows Inno Setup script rendering and installer compilation for InferYard Studio."""

from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
from pathlib import Path
from typing import Protocol

import release_common as common


class InstallerRunner(Protocol):
    def __call__(
        self,
        args: list[str],
        *,
        check: bool = ...,
    ) -> subprocess.CompletedProcess[bytes] | subprocess.CompletedProcess[str]: ...

DEFAULT_INNO_COMPILER = r"C:\Program Files (x86)\Inno Setup 6\ISCC.exe"


def resolve_inno_compiler() -> str:
    override = os.environ.get("INNO_SETUP_COMPILER", "").strip()
    if override:
        return override
    return shutil.which("ISCC.exe") or DEFAULT_INNO_COMPILER


INNO_COMPILER = resolve_inno_compiler()

_INNO_PATH_CODE = r"""
[Code]
const
  EnvRegKey = 'Environment';
  EnvPathValue = 'Path';

function NormalizePathEntry(const Value: String): String;
begin
  Result := Trim(Value);
  if Length(Result) >= 2 then
  begin
    if (Result[1] = '"') and (Result[Length(Result)] = '"') then
      Result := Trim(Copy(Result, 2, Length(Result) - 2));
  end;
  Result := RemoveBackslashUnlessRoot(Result);
end;

procedure AddDirToUserPath(const Dir: String);
var
  CurrentPath, Remaining, Entry, NormTarget, CleanPath: String;
  SepPos: Integer;
begin
  NormTarget := NormalizePathEntry(Dir);
  if NormTarget = '' then
    Exit;
  if not RegQueryStringValue(HKEY_CURRENT_USER, EnvRegKey, EnvPathValue, CurrentPath) then
    CurrentPath := '';
  Remaining := CurrentPath;
  CleanPath := '';
  while Remaining <> '' do
  begin
    SepPos := Pos(';', Remaining);
    if SepPos > 0 then
    begin
      Entry := Copy(Remaining, 1, SepPos - 1);
      Delete(Remaining, 1, SepPos);
    end
    else
    begin
      Entry := Remaining;
      Remaining := '';
    end;
    if Trim(Entry) <> '' then
    begin
      if CompareText(NormalizePathEntry(Entry), NormTarget) = 0 then
        Exit;
      if CleanPath <> '' then
        CleanPath := CleanPath + ';';
      CleanPath := CleanPath + Trim(Entry);
    end;
  end;
  if CleanPath <> '' then
    CleanPath := CleanPath + ';' + NormTarget
  else
    CleanPath := NormTarget;
  RegWriteExpandStringValue(HKEY_CURRENT_USER, EnvRegKey, EnvPathValue, CleanPath);
end;

procedure RemoveDirFromUserPath(const Dir: String);
var
  CurrentPath, Remaining, Entry, NormTarget, NewPath: String;
  SepPos: Integer;
  Removed: Boolean;
begin
  NormTarget := NormalizePathEntry(Dir);
  if NormTarget = '' then
    Exit;
  if not RegQueryStringValue(HKEY_CURRENT_USER, EnvRegKey, EnvPathValue, CurrentPath) then
    Exit;
  Remaining := CurrentPath;
  NewPath := '';
  Removed := False;
  while Remaining <> '' do
  begin
    SepPos := Pos(';', Remaining);
    if SepPos > 0 then
    begin
      Entry := Copy(Remaining, 1, SepPos - 1);
      Delete(Remaining, 1, SepPos);
    end
    else
    begin
      Entry := Remaining;
      Remaining := '';
    end;
    if Trim(Entry) <> '' then
    begin
      if CompareText(NormalizePathEntry(Entry), NormTarget) = 0 then
        Removed := True
      else
      begin
        if NewPath <> '' then
          NewPath := NewPath + ';';
        NewPath := NewPath + Trim(Entry);
      end;
    end;
  end;
  if not Removed then
    Exit;
  if NewPath = '' then
    RegDeleteValue(HKEY_CURRENT_USER, EnvRegKey, EnvPathValue)
  else
    RegWriteExpandStringValue(HKEY_CURRENT_USER, EnvRegKey, EnvPathValue, NewPath);
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if (CurStep = ssPostInstall) and WizardIsTaskSelected('addtopath') then
    AddDirToUserPath(ExpandConstant('{app}\bin'));
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usPostUninstall then
    RemoveDirFromUserPath(ExpandConstant('{app}\bin'));
end;
"""


def inno_path(path: Path) -> str:
    return str(path.resolve()).replace("/", "\\")


def render_windows_installer_script(archive: Path, distribution: Path, version: str) -> str:
    executable = common.executable_name("windows-amd64")
    cli_path = distribution / common.packaged_cli_relpath("windows-amd64")
    daemon_path = distribution / common.packaged_daemon_relpath("windows-amd64")
    header = f"""[Setup]
AppName=InferYard Studio
AppVersion={version}
AppVerName=InferYard Studio {version}
AppPublisher=EvoLocal Lab
DefaultDirName={{autopf}}\\InferYard Studio
DefaultGroupName=InferYard Studio
PrivilegesRequired=lowest
PrivilegesRequiredOverridesAllowed=dialog
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
ChangesEnvironment=yes
OutputDir={inno_path(archive.parent)}
OutputBaseFilename={archive.stem}
LicenseFile={inno_path(distribution / "LICENSE")}
InfoBeforeFile={inno_path(distribution / "README.txt")}
SetupIconFile={inno_path(distribution / "icon.ico")}
UninstallDisplayName=InferYard Studio
UninstallDisplayIcon={{app}}\\icon.ico
VersionInfoVersion={version}.0
VersionInfoCompany=EvoLocal Lab
VersionInfoDescription=InferYard Studio Installer
VersionInfoProductName=InferYard Studio
VersionInfoProductVersion={version}.0
AllowNoIcons=yes
DisableProgramGroupPage=yes
WizardStyle=modern
Compression=lzma2
SolidCompression=yes

[Tasks]
Name: "addtopath"; Description: "Add InferYard CLI (inferyard) to user PATH"

[Files]
Source: "{inno_path(distribution / executable)}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(cli_path)}"; DestDir: "{{app}}\\bin"; Flags: ignoreversion
Source: "{inno_path(daemon_path)}"; DestDir: "{{app}}\\bin"; Flags: ignoreversion
Source: "{inno_path(distribution / "LICENSE")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "THIRD_PARTY_NOTICES.txt")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "README.txt")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "icon.ico")}"; DestDir: "{{app}}"; Flags: ignoreversion
Source: "{inno_path(distribution / "catalog.bundle.json")}"; DestDir: "{{app}}"; Flags: ignoreversion

[Icons]
Name: "{{group}}\\InferYard Studio"; Filename: "{{app}}\\inferyard-studio.exe"; IconFilename: "{{app}}\\icon.ico"; Check: not WizardNoIcons

[Registry]
Root: HKCU; Subkey: "Software\\Classes\\inferyard"; ValueType: string; ValueName: ""; ValueData: "URL:InferYard Protocol"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\\Classes\\inferyard"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""
Root: HKCU; Subkey: "Software\\Classes\\inferyard\\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{{app}}\\icon.ico,0"
Root: HKCU; Subkey: "Software\\Classes\\inferyard\\shell\\open\\command"; ValueType: string; ValueName: ""; ValueData: "\"\"{{app}}\\inferyard-studio.exe\"\" \"\"%1\"\""

[UninstallDelete]
Type: filesandordirs; Name: "{{app}}"
"""
    return header + _INNO_PATH_CODE


def compile_windows_installer(
    archive: Path,
    distribution: Path,
    version: str,
    *,
    run: InstallerRunner = subprocess.run,
) -> None:
    script = render_windows_installer_script(archive, distribution, version)
    with tempfile.TemporaryDirectory() as directory:
        script_path = Path(directory) / "installer.iss"
        script_path.write_text(script, encoding="utf-8-sig")
        run([resolve_inno_compiler(), "/Qp", str(script_path)], check=True)

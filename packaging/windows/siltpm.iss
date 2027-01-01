; Silt (siltpm) Windows Setup Installer (Inno Setup 6)
; Build with: iscc /DAppVersion=1.0.0 packaging\windows\siltpm.iss

#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif

[Setup]
AppId={{8D6B5F2E-1B3A-4C9C-9F6B-74C9C5B9E110}
AppName=Silt (siltpm)
AppVersion={#AppVersion}
AppPublisher=Silt
AppPublisherURL=https://github.com/piyushgargog/silt
DefaultDirName={autopf}\Silt
DefaultGroupName=Silt
PrivilegesRequiredOverridesAllowed=dialog
OutputDir=..\..\dist
OutputBaseFilename=siltpm-windows-amd64-setup
Compression=lzma2
SolidCompression=yes
ChangesEnvironment=yes
ArchitecturesInstallIn64BitMode=x64compatible
WizardStyle=modern

[Tasks]
Name: "addtopath"; Description: "Add Silt (siltpm and siltpmd) to PATH"; GroupDescription: "System integration:"; Flags: checkedonce

[Files]
Source: "..\..\stage\siltpm-windows-amd64\siltpm.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "..\..\stage\siltpm-windows-amd64\siltpmd.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "..\..\README.md"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{group}\Silt README"; Filename: "{app}\README.md"
Name: "{group}\Uninstall Silt"; Filename: "{uninstallexe}"

[Code]
const
  EnvKey = 'SYSTEM\CurrentControlSet\Control\Session Manager\Environment';
  UserEnvKey = 'Environment';

function GetEnvKey(): String;
begin
  if IsAdminInstallMode then
    Result := EnvKey
  else
    Result := UserEnvKey;
end;

procedure EnvAddPath(Path: String);
var
  Paths: String;
  RootKey: Integer;
begin
  if IsAdminInstallMode then
    RootKey := HKEY_LOCAL_MACHINE
  else
    RootKey := HKEY_CURRENT_USER;
  if not RegQueryStringValue(RootKey, GetEnvKey(), 'Path', Paths) then
    Paths := '';
  if Pos(';' + Uppercase(Path) + ';', ';' + Uppercase(Paths) + ';') = 0 then
  begin
    if (Paths <> '') and (Paths[Length(Paths)] <> ';') then
      Paths := Paths + ';';
    Paths := Paths + Path;
    RegWriteExpandStringValue(RootKey, GetEnvKey(), 'Path', Paths);
  end;
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if (CurStep = ssPostInstall) and WizardIsTaskSelected('addtopath') then
    EnvAddPath(ExpandConstant('{app}\bin'));
end;

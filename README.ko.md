# Rise of Eros 커뮤니티 오프라인판

[简体中文](README.md) · [繁體中文](README.zh-TW.md) · [English](README.en.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Русский](README.ru.md)

Rise of Eros 원본 클라이언트를 내 PC의 서버에 연결해 플레이하는 무료 오픈소스 커뮤니티 프로젝트입니다. 공식 온라인 서비스와 실제 결제에는 연결하지 않습니다.

## 지금 즐길 수 있는 기능

- **기본적으로 이용 가능**: 스테이지, 소환, 장비, GM 관리 화면, 스킨, 보상 상자 열기, 밀실. 일부 특수 스테이지와 스테이지 보상 및 진행도는 아직 구현되지 않았습니다.
- **개선 중**: 일부 캐릭터 강화는 이미 이용할 수 있습니다. 일부 임무 탭, 업적, 활동 보상 상자의 수령 기능은 아직 미완성입니다. 모든 부가 기능을 재현하는 것이 목표는 아닙니다.
- 프로젝트는 초기 단계지만 주요 기능은 안정적으로 플레이할 수 있습니다. 심각한 문제가 있으면 버전, 문제가 발생한 화면과 재현 절차를 [Issues](https://github.com/712123846456zcj/REros_Offline/issues)에 남겨 주세요.

## 다운로드 및 실행

**Windows x64 PC 전용입니다. 전체 통합 패키지는 약 34 GB입니다. 모바일판이 아닙니다. 정말 아닙니다. 휴대폰 화면은 작아서 조작하기 불편하니 만들지 않았습니다.**

- [GitHub Releases v0.1.1](https://github.com/712123846456zcj/REros_Offline/releases/tag/v0.1.1): 서버 전용 릴리스 기록 및 소스(전체 오프라인 캐시와 클라이언트는 포함하지 않음). 연구용 또는 직접 환경을 준비하는 사용자용.
- [바이두 클라우드 (암호 udv2)](https://pan.baidu.com/s/1tHfaLnnSWPFKojnQumHinQ?pwd=udv2): `RiseOfEros_Offline_0.1.1_full-patch_windows-x64.zip`은 **전체 오프라인 패치**(약 4GB, `offline_cache`와 `RiseOfEros_Server\data\offline_cdn` 포함)입니다. 0.1.0 전체 통합 패키지가 있다면 루트에 덮어서 업데이트하세요. 신규 사용자는 같은 위치의 본체 패키지 `RiseOfEros_Offline_0.1.0_windows-x64_full.zip`(원본 클라이언트 포함)을 먼저 받은 뒤 이 패치를 덮어 적용하세요.

패치 적용: 게임과 런처를 종료한 뒤 패치 안의 모든 폴더/파일을 통합 패키지 루트에 풀고 같은 이름의 파일을 덮어씁니다. 이 패치에는 `offline_cache`가 포함되어 있습니다. 처음 「게임 시작」을 누르면 런처가 약 4.3 GB의 `offline_cache`를 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros`로 복사한 뒤 클라이언트를 실행합니다. 복사가 끝나면 인터넷 없이도 실행됩니다. `offline_cache`는 패키지 루트에 보관하세요(로컬 캐시를 지우면 다시 필요합니다).

1. 압축을 풀면 `RiseOfEros_client`, `RiseOfEros_Server`, 런처 등이 나옵니다. 영문 경로의 같은 폴더에 두세요. 이전 패키지를 업데이트할 때는 full-patch 안의 모든 파일을 패키지 루트에 덮어 적용하세요.
2. `RiseOfEros.OfflineLauncher.exe`를 열고 로컬 계정을 만들거나 로그인하세요.
3. 「게임 시작」을 누르면 로컬 서버와 클라이언트가 함께 실행됩니다. 터미널을 열 필요 없이, 서버 데이터 디렉터리를 보관하면 로컬 저장 데이터도 유지됩니다. 런처의 「서버 중지」 버튼으로 로컬 서버만 종료할 수 있습니다.

## 빌드 및 설정

- `RiseOfEros_Server/`: Go 1.27 이상, CGO 불필요. 해당 디렉터리에서 `go build -o bin/riseofeseros.exe ./cmd/riseofeseros`를 실행하세요. `configs/config.json`에서 데이터 디렉터리와 수신 주소를 설정합니다. 기본값은 로컬 연결 전용이며, GM 관리 화면을 인터넷에 공개하지 마세요.
- 공개 소스는 서버뿐입니다. 오프라인 런처와 클라이언트 패치는 통합 배포판에만 포함되며 Git에는 포함되지 않습니다. 런처는 같은 폴더 아래의 `RiseOfEros_client/RiseOfEros.exe`와 `RiseOfEros_Server/riseofeseros.exe`만 찾으므로 경로를 설정할 필요가 없습니다.
- 소스를 빌드하는 것만으로 전체 게임이 설치되지는 않습니다. 호환되는 클라이언트 패치와 서버 초기 데이터가 별도로 필요합니다. 저장소에는 원본 클라이언트 전체나 개인 저장 데이터가 포함되지 않습니다.

## 피드백과 로그

문제가 있으면 [Issues](https://github.com/712123846456zcj/REros_Offline/issues)에 아래 내용을 함께 남겨 주세요:

1. **버전**: 배포 파일 이름(예: `RiseOfEros_Offline_0.1.1_full-patch_windows-x64.zip`)과 전체 오프라인 패치 적용 여부.
2. **문제**: 어느 화면/동작에서 발생했는지, 재현 단계, 스크린샷.
3. **로그** (가능하면 둘 다):

| 로그 | 위치 | 설명 |
|------|------|------|
| 서버 로그 | `RiseOfEros_Server\launcher-server.log` | 통합 패키지 루트의 `RiseOfEros_Server` 폴더 안. 런처가 서버를 실행하는 동안 기록됩니다. 서버 오류, 포트 충돌, API 이상은 여기서 확인하세요. 소스에서 직접 실행하면 터미널에 출력됩니다. |
| 클라이언트 로그 | `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros\Player.log` | 이번 실행의 클라이언트 로그. 같은 폴더의 `Player-prev.log`는 이전 실행 로그입니다. 멈춤/크래시 후 재시작했다면 둘 다 첨부하세요. |

클라이언트 로그 폴더는 `Win + R`에 `%USERPROFILE%\AppData\LocalLow\Pinkcore\Rise of Eros`를 붙여 넣고 Enter를 누르면 열립니다.

- 로그 파일은 Issue 입력란에 끌어다 놓을 수 있습니다(`.log` / `.txt` 또는 `.zip`). 첨부가 어려우면 마지막 100줄 정도를 코드 블록에 붙여 주세요.
- 포트 충돌 확인 시 명령 프롬프트에서 `netstat -ano | findstr "7777 8080 8082 8443"`을 실행하고 출력도 함께 붙여 주세요.
- 로그에는 로컬 사용자 이름이나 설치 경로가 포함될 수 있으니 올리기 전에 확인하세요.

이 프로젝트는 게임 개발사 및 배급사와 무관합니다. 게임 리소스와 상표는 각 권리자에게 귀속됩니다.

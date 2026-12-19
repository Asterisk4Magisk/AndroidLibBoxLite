"""Build sing-ffi Kotlin bindings plus a CLI sharing one sing-box library (Python 3.10+)."""
import argparse
import json
import os
import pathlib
import platform
import re
import shutil
import stat
import subprocess
import tempfile
import zipfile

from prepare_sources import prepare_probe_cache, prepare_sources, replace_once
from check_upstream import pinned, MODULE, FORK

ARCHES = {
    'arm': ('armeabi-v7a', 'armv7a-linux-androideabi'),
    'arm64': ('arm64-v8a', 'aarch64-linux-android'),
    '386': ('x86', 'i686-linux-android'),
    'amd64': ('x86_64', 'x86_64-linux-android'),
}


def copy_writable(source, target):
    target = pathlib.Path(target)
    if target.exists():
        target.chmod(stat.S_IREAD | stat.S_IWRITE)
    return shutil.copyfile(source, target)


def writable_directories(root):
    # copytree preserves the Unix module cache's read-only directory modes.
    for directory, _, _ in os.walk(root, followlinks=False):
        path = pathlib.Path(directory)
        path.chmod(path.stat().st_mode | stat.S_IRWXU)


def reset_staging(work):
    stage = work / 'androidlibbox-staging'
    marker = stage / '.owned-by-build-shared'
    if stage.exists():
        if stage.is_symlink() or stage.resolve().parent != work.resolve() or not marker.is_file():
            raise ValueError(f'Refusing to replace unrecognized staging directory: {stage}')
        writable_directories(stage)
        shutil.rmtree(stage)
    stage.mkdir()
    marker.touch()
    return stage


def run(command, cwd, env, log=None):
    print('+ ' + ' '.join(map(str, command)), flush=True)
    if log:
        # Retain live compiler diagnostics even if the build is interrupted.
        with pathlib.Path(log).open('w', encoding='utf-8') as output:
            result = subprocess.run(list(map(str, command)), cwd=cwd, env=env,
                                    stdout=output, stderr=subprocess.STDOUT)
        output = pathlib.Path(log).read_text(encoding='utf-8', errors='replace')
        if result.returncode:
            raise RuntimeError(output)
        return output.strip()
    result = subprocess.run(list(map(str, command)), cwd=cwd, env=env, text=True, errors='replace',
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if result.returncode:
        raise RuntimeError(result.stdout)
    return result.stdout.strip()


def package_aar(baseline, target, launchers):
    with zipfile.ZipFile(baseline) as original, zipfile.ZipFile(target, 'w', zipfile.ZIP_DEFLATED) as package:
        expected = {f'jni/{abi}/libbox.so' for abi in launchers}
        actual = {name for name in original.namelist() if name.startswith('jni/') and name.endswith('.so')}
        if actual != expected:
            raise ValueError(f'Unexpected sing-ffi native entries: {actual}')
        for entry in original.infolist():
            if entry.filename in expected:
                entry.external_attr = 0o100755 << 16
            package.writestr(entry, original.read(entry))
        for abi, path in launchers.items():
            entry = zipfile.ZipInfo(f'jni/{abi}/libsing-box.so')
            entry.compress_type = zipfile.ZIP_DEFLATED
            entry.external_attr = 0o100755 << 16
            package.writestr(entry, path.read_bytes())


def prepare_ffi(source, env):
    # The Android builder compiles the generated Kotlin in a temporary
    # directory. Retain the exact compiler input for libbox-sources.jar.
    module = 'github.com/sagernet/sing-ffi'
    info = json.loads(run(['go', 'mod', 'download', '-json', module], source, env))
    staged = source.parent / 'sing-ffi'
    shutil.copytree(info['Dir'], staged, copy_function=copy_writable)
    builder = staged / 'internal/android/build.go'
    text = replace_once(builder.read_text(encoding='utf-8'),
        'source := filepath.Join(work, name+".kt")',
        'source := filepath.Join(filepath.Dir(artifact), name+".kt")')
    if os.name == 'nt':
        # kotlinc.bat splits unquoted arguments at '=' (both -J-XX and -Xjdk-release).
        # Call the same compiler directly with the upstream compiler arguments.
        text = replace_once(text,
            'compile := exec.CommandContext(ctx, "kotlinc", append(args, "-J-XX:ActiveProcessorCount="+procs, source)...)',
            '''jar, err := jvm.CoroutinesJar()
		if err != nil {
			return err
		}
		compiler := filepath.Join(filepath.Dir(jar), "kotlin-compiler.jar")
		flags := []string{"-XX:ActiveProcessorCount="+procs, "-cp", compiler, "org.jetbrains.kotlin.cli.jvm.K2JVMCompiler"}
		compile := exec.CommandContext(ctx, "java", append(append(flags, args...), source)...)''')
    builder.write_text(text, encoding='utf-8')
    run(['go', 'mod', 'edit', f'-replace={module}={staged}'], source, env)
    return info['Version']


def build_system_dns_helper(repo, stage, target, env):
    sdk = pathlib.Path(env['ANDROID_HOME']).resolve()
    android_jar = sdk / 'platforms/android-37.0/android.jar'
    d8 = sdk / 'build-tools/37.0.0/lib/d8.jar'
    for required in (android_jar, d8):
        if not required.is_file():
            raise ValueError(f'Android SDK component missing: {required}')
    suffix = '.exe' if os.name == 'nt' else ''
    java_home = env.get('JAVA_HOME')
    def java_tool(name):
        return pathlib.Path(java_home) / 'bin' / (name + suffix) if java_home else name + suffix
    classes = stage / 'system-dns-classes'
    dex = stage / 'system-dns-dex'
    classes.mkdir()
    dex.mkdir()
    run([java_tool('javac'), '--release', '8', '-classpath', android_jar,
         '-d', classes, *sorted((repo / 'native/systemdns/java').rglob('*.java'))], repo, env)
    run([java_tool('java'), '-cp', d8, 'com.android.tools.r8.D8', '--release',
         '--min-api', '26', '--lib', android_jar, '--output', dex,
         *sorted(classes.rglob('*.class'))], repo, env)
    if sorted(path.name for path in dex.iterdir()) != ['classes.dex']:
        raise ValueError('System DNS helper must fit in one dex')
    shutil.copyfile(dex / 'classes.dex', target)


def build(args, work):
    repo = pathlib.Path(__file__).resolve().parents[1]
    env = os.environ.copy()
    for name in ('GOOS', 'GOARCH', 'GOARM', 'CC', 'CXX', 'CGO_ENABLED'):
        env.pop(name, None)
    temp = work / 'tmp'
    temp.mkdir(parents=True, exist_ok=True)
    env.update(TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp))
    ndk = pathlib.Path(env['ANDROID_NDK_HOME']).resolve()
    host = {'Windows': 'windows-x86_64', 'Linux': 'linux-x86_64', 'Darwin': 'darwin-x86_64'}[platform.system()]
    suffix = '.exe' if os.name == 'nt' else ''
    clang = ndk / 'toolchains/llvm/prebuilt' / host / ('bin/clang' + suffix)
    if not clang.is_file():
        raise ValueError(f'NDK clang missing: {clang}')
    version = pinned(repo)
    module = json.loads(run(['go', 'mod', 'download', '-json', MODULE], repo, env))
    if module.get('Path') != FORK or module.get('Version') != version:
        raise ValueError('Downloaded module does not match the pinned fork')
    stage = reset_staging(work)
    source = stage / 'sing-box'
    shutil.copytree(module['Dir'], source, copy_function=copy_writable)
    writable_directories(source)
    # JNI and CLI share the explicitly maintained local feature set.
    tags = (repo / 'build_tags.txt').read_text().strip()
    if not tags or any(not re.fullmatch(r'[A-Za-z0-9_]+', tag) for tag in tags.split(',')):
        raise ValueError('Invalid build_tags.txt')
    prepare_sources(repo, source)
    build_system_dns_helper(repo, stage, source / 'common/androidcli/systemdns/helper.dex', env)
    dns = run(['go', 'list', '-m', '-f', '{{.Version}}', 'github.com/miekg/dns'], repo, env)
    run(['go', 'mod', 'edit', '-go=' + run(['go', 'list', '-m', '-f', '{{.GoVersion}}'], repo, env),
         '-require=github.com/miekg/dns@' + dns], source, env)
    run(['go', 'mod', 'download', 'github.com/miekg/dns'], source, env)
    prepare_probe_cache(repo, source, env)
    ffi = prepare_ffi(source, env)
    # Keep the upstream Android generator, Kotlin API, JNI runtime and R8 rules.
    # The C entry point belongs to the same library, outside the Kotlin API.
    manifest = source / 'experimental/libbox/ffi.json'
    config = json.loads(manifest.read_text(encoding='utf-8'))
    config['exclude'].append('AndroidBoxCLI_v1')
    config['build']['tags'] = tags.split(',')
    android, = [p for p in config['platforms'] if p.get('id') == 'android-main']
    android.update(min_sdk=args.api, targets=args.arch, ndk_version='', output=(stage / 'baseline.aar').as_posix())
    manifest.write_text(json.dumps(config, indent=2), encoding='utf-8')
    # Cronet's exact archive name is rejected by Go 1.27.4's cgo flag filter.
    env['CGO_LDFLAGS_ALLOW'] = r'-l:libcronet\.a'
    run(['go', 'tool', 'sing-ffi', 'build', manifest, '--platform', 'android-main', '--set', f'VERSION={version[1:]}'],
        source, env, work / 'sing-ffi.log')
    launchers = {}
    for arch in args.arch:
        abi, triple = ARCHES[arch]
        output = stage / abi
        output.mkdir()
        launcher = output / 'libsing-box.so'
        run([clang, f'--target={triple}{args.api}', '-O2', '-fPIC', '-Wl,-z,max-page-size=16384',
             '-Wl,--build-id=none', '-Wl,-s', '-fPIE', '-pie', '-Wall', '-Wextra', '-Werror',
             '-o', launcher, repo / 'native/cli/launcher.c', '-ldl'], repo, env)
        launchers[abi] = launcher
    aar = stage / 'libbox.aar'
    package_aar(stage / 'baseline.aar', aar, launchers)
    target = pathlib.Path(args.output).resolve()
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(aar, target)
    with zipfile.ZipFile(target.with_name(target.stem + '-sources.jar'), 'w', zipfile.ZIP_DEFLATED) as jar:
        kotlin = config['name'] + '.kt'
        jar.write(stage / kotlin, android['java_package'].replace('.', '/') + '/' + kotlin)
    (work / 'build-info.json').write_text(json.dumps({'core': version, 'abis': args.arch,
        'sing-ffi': ffi,
        'tags': tags, 'ldflags': config['build']['ldflags'].replace('${VERSION}', version[1:]),
        'output': str(target)}, indent=2))
    print(f'Built {target}', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--arch', nargs='+', choices=ARCHES, default=list(ARCHES))
    parser.add_argument('--api', type=int, default=26)
    parser.add_argument('--output', default='libbox.aar')
    parser.add_argument('--work-dir', help='Retain native artifacts, generated sources and build logs')
    args = parser.parse_args()
    if args.api < 26 or len(args.arch) != len(set(args.arch)):
        parser.error('API must be >= 26 and architectures must be unique')
    if args.work_dir:
        work = pathlib.Path(args.work_dir).resolve()
        work.mkdir(parents=True, exist_ok=True)
        build(args, work)
    else:
        with tempfile.TemporaryDirectory(prefix='box-shared-') as directory:
            build(args, pathlib.Path(directory))


if __name__ == '__main__':
    main()

// Command android builds the agent's app for Android phones, bin/orbita.apk,
// with the tools of the Android SDK and a JDK, without Gradle:
//
//	go run ./android [-agent bin/cluster-android-arm64] [-abi arm64-v8a] [-o bin/orbita.apk]
//
// Android installs an update only over an app signed with the same key, so
// the key lives outside the project: ~/.orbita/android.jks, created on the
// first build, or the file named by ORBITA_ANDROID_KEYSTORE.
package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const minSDK = "26"

func main() {
	log.SetFlags(0)
	agent := flag.String("agent", "bin/cluster-android-arm64", "agent program to put into the app")
	abi := flag.String("abi", "arm64-v8a", "processor of the agent program")
	out := flag.String("o", "bin/orbita.apk", "result")
	flag.Parse()
	if err := build(*agent, *abi, *out); err != nil {
		log.Fatal("APK: ", err)
	}
}

func build(agent, abi, out string) error {
	sdk, err := findSDK()
	if err != nil {
		return err
	}
	tools, err := latest(filepath.Join(sdk, "build-tools", "*"))
	if err != nil {
		return err
	}
	platform, err := latest(filepath.Join(sdk, "platforms", "android-*", "android.jar"))
	if err != nil {
		return err
	}
	name, code, err := version()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "orbita-apk-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	at := func(n string) string { return filepath.Join(tmp, n) }
	tool := func(n string) string { return filepath.Join(tools, n) }

	if err := run(tool("aapt2"), "compile", "--dir", "android/app/res", "-o", at("res.zip")); err != nil {
		return err
	}
	if err := run(tool("aapt2"), "link", "-I", platform, "--manifest", "android/app/AndroidManifest.xml", "--java", at("gen"),
		"--min-sdk-version", minSDK, "--target-sdk-version", "28", "--version-name", name, "--version-code", strconv.Itoa(code), "-o", at("base.apk"), at("res.zip")); err != nil {
		return err
	}
	if err := writeWords(at("gen/org/orbita/agent/Words.java")); err != nil {
		return err
	}
	sources, _ := filepath.Glob("android/app/java/org/orbita/agent/*.java")
	args := append([]string{"-encoding", "UTF-8", "-Xlint:-options", "--release", "11", "-classpath", platform, "-d", at("classes"), at("gen/org/orbita/agent/R.java"), at("gen/org/orbita/agent/Words.java")}, sources...)
	if err := run("javac", args...); err != nil {
		return err
	}
	classes, _ := filepath.Glob(at("classes/org/orbita/agent/*.class"))
	args = append([]string{"-cp", tool("lib/d8.jar"), "com.android.tools.r8.D8", "--release", "--lib", platform, "--min-api", minSDK, "--output", tmp}, classes...)
	if err := run("java", args...); err != nil {
		return err
	}
	if err := pack(at("base.apk"), at("full.apk"), map[string]string{"classes.dex": at("classes.dex"), "lib/" + abi + "/liborbita.so": agent}); err != nil {
		return err
	}
	if err := run(tool("zipalign"), "-f", "4", at("full.apk"), at("aligned.apk")); err != nil {
		return err
	}
	store, pass, err := keystore()
	if err != nil {
		return err
	}
	cmd := exec.Command("java", "-jar", tool("lib/apksigner.jar"), "sign", "--ks", store, "--ks-pass", "env:ORBITA_KS", "--v4-signing-enabled", "false", "--out", at("signed.apk"), at("aligned.apk"))
	cmd.Env = append(os.Environ(), "ORBITA_KS="+pass)
	if err := runCmd(cmd); err != nil {
		return err
	}
	if err := copyFile(at("signed.apk"), out); err != nil {
		return err
	}
	log.Printf("%s: %s (%d), %s", out, name, code, abi)
	return nil
}

// writeWords makes the class with the translations of lang/*.json.
func writeWords(to string) error {
	files, err := filepath.Glob("lang/*.json")
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("package org.orbita.agent;\n\nfinal class Words {\n    static String[] of(String lang) {\n        switch (lang) {\n")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var c struct {
			Android map[string]string `json:"android"`
		}
		if err := json.Unmarshal(data, &c); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		fmt.Fprintf(&b, "            case %q: return new String[] {\n", strings.TrimSuffix(filepath.Base(f), ".json"))
		for _, k := range slices.Sorted(maps.Keys(c.Android)) {
			fmt.Fprintf(&b, "                %s, %s,\n", strconv.QuoteToASCII(k), strconv.QuoteToASCII(c.Android[k]))
		}
		b.WriteString("            };\n")
	}
	b.WriteString("            default: return null;\n        }\n    }\n}\n")
	return os.WriteFile(to, []byte(b.String()), 0o600)
}

func findSDK() (string, error) {
	home, _ := os.UserHomeDir()
	for _, d := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Android", "Sdk"),
		filepath.Join(home, "Android", "Sdk"), filepath.Join(home, "Library", "Android", "sdk")} {
		if d == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "build-tools")); err == nil {
			return d, nil
		}
	}
	return "", errors.New("Android SDK not found, set ANDROID_HOME")
}

var numbers = regexp.MustCompile(`\d+`)

// latest picks the path with the highest version, 36.1 over 36 and 9.
func latest(pattern string) (string, error) {
	found, _ := filepath.Glob(pattern)
	best, top := "", []int{}
	for _, p := range found {
		part := filepath.Base(p)
		if part == "android.jar" {
			part = filepath.Base(filepath.Dir(p))
		}
		if strings.Contains(part, "-ext") || strings.Contains(part, "rc") {
			continue // previews
		}
		var v []int
		for _, s := range numbers.FindAllString(part, -1) {
			n, _ := strconv.Atoi(s)
			v = append(v, n)
		}
		if len(v) > 0 && (best == "" || newer(v, top)) {
			best, top = p, v
		}
	}
	if best == "" {
		return "", fmt.Errorf("nothing at %s, install it with sdkmanager", pattern)
	}
	return best, nil
}

func newer(a, b []int) bool {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) > len(b)
}

// version reads the version of Orbita; 1.7 and 1.7.2 become 10700 and 10702.
func version() (string, int, error) {
	src, err := os.ReadFile("queue.go")
	if err != nil {
		return "", 0, fmt.Errorf("run it in the folder native: %w", err)
	}
	m := regexp.MustCompile(`(?m)^const version = "(\d+)\.(\d+)(?:\.(\d+))?"`).FindStringSubmatch(string(src))
	if m == nil {
		return "", 0, errors.New("no version in queue.go")
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	name := strings.TrimSuffix(strings.Join(m[1:], "."), ".")
	return name, major*10000 + minor*100 + patch, nil
}

// pack copies an archive as it is and adds files to it.
func pack(from, to string, files map[string]string) error {
	r, err := zip.OpenReader(from)
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for _, e := range r.File {
		if err := w.Copy(e); err != nil {
			return err
		}
	}
	for name, path := range files {
		if err := addFile(w, name, path); err != nil {
			return err
		}
	}
	return w.Close()
}

func addFile(w *zip.Writer, name, path string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := w.Create(name)
	if err == nil {
		_, err = io.Copy(out, in)
	}
	return err
}

func keystore() (path, pass string, err error) {
	pass = os.Getenv("ORBITA_ANDROID_KEYSTORE_PASSWORD")
	if pass == "" {
		pass = "orbita-agent" // the file itself is the secret
	}
	if path = os.Getenv("ORBITA_ANDROID_KEYSTORE"); path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		path = filepath.Join(home, ".orbita", "android.jks")
	}
	if _, err := os.Stat(path); err == nil {
		return path, pass, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", "", err
	}
	// keytool, started this way because it is often missing from PATH.
	cmd := exec.Command("java", "-m", "java.base/sun.security.tools.keytool.Main", "-genkeypair", "-keystore", path, "-storepass:env", "ORBITA_KS", "-alias", "orbita", "-keyalg", "RSA", "-keysize", "3072",
		"-validity", "20000", "-dname", "CN=Orbita agent")
	cmd.Env = append(os.Environ(), "ORBITA_KS="+pass)
	if err := runCmd(cmd); err != nil {
		return "", "", err
	}
	os.Chmod(path, 0o600)
	log.Printf("A signing key was created: %s. Keep a copy: without it phones cannot install updates over the app.", path)
	return path, pass, nil
}

func copyFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o644)
}

func run(name string, args ...string) error { return runCmd(exec.Command(name, args...)) }

func runCmd(cmd *exec.Cmd) error {
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", strings.TrimSuffix(filepath.Base(cmd.Path), ".exe"), err, out)
	}
	return nil
}

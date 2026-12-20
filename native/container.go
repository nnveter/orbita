package main

// Container projects build and run with Docker on the hosting device, the way
// Dokploy and Railway do: from a Dockerfile, with Nixpacks, Railpack or Cloud
// Native Buildpacks, or straight from a registry image. The device builds the
// image itself from the deployment source (cached by source digest), so no
// registry is needed. Containers get hard CPU and memory limits, the project's
// environment and, optionally, a persistent volume on a pinned device.
//
// Docker gives root-equivalent access to the device, so agents only offer it
// with -allow-docker.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Container settings shared by projects, services and replica specs.
type Container struct {
	Builder    string `json:",omitempty"` // dockerfile, nixpacks, railpack, buildpacks, image
	Dockerfile string `json:",omitempty"` // path inside the project folder
	Image      string `json:",omitempty"` // registry image for the image builder
	Port       int    `json:",omitempty"` // port the container listens on
	Volume     string `json:",omitempty"` // container path kept on the device
	Device     string `json:",omitempty"` // device the project is pinned to
}

var builders = []string{"dockerfile", "nixpacks", "railpack", "buildpacks", "image"}
var imagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)
var volumePattern = regexp.MustCompile(`^/[A-Za-z0-9._/-]{0,200}$`)

const buildpacksBuilder = "paketobuildpacks/builder-jammy-base"

// validContainer checks container settings and fills defaults.
func validContainer(c *Container, kind string, replicas int) error {
	if kind != "docker" {
		if c.Device != "" && !safeName.MatchString(c.Device) {
			return bad("Некорректное имя устройства")
		}
		*c = Container{Device: c.Device}
		return nil
	}
	if c.Builder == "" {
		c.Builder = "dockerfile"
	}
	ok := false
	for _, b := range builders {
		ok = ok || b == c.Builder
	}
	if !ok {
		return bad("Способ сборки: Dockerfile, Nixpacks, Railpack, Buildpacks или готовый образ")
	}
	if c.Port == 0 {
		c.Port = 3000
	}
	if c.Port < 1 || c.Port > 65535 {
		return bad("Порт контейнера должен быть в диапазоне от 1 до 65535")
	}
	if c.Builder == "image" {
		c.Image = strings.ToLower(strings.TrimSpace(c.Image))
		if !imagePattern.MatchString(c.Image) {
			return bad("Укажите образ в формате имя:тег, например nginx:1.27 или ghcr.io/owner/app:latest")
		}
	} else {
		c.Image = ""
	}
	if c.Builder == "dockerfile" {
		if c.Dockerfile == "" {
			c.Dockerfile = "Dockerfile"
		}
		if !relPath(c.Dockerfile) {
			return bad("Путь к Dockerfile указывается относительно папки проекта")
		}
	} else {
		c.Dockerfile = ""
	}
	if c.Volume != "" {
		if !volumePattern.MatchString(c.Volume) {
			return bad("Путь тома указывается внутри контейнера, например /data")
		}
		if c.Device == "" {
			return bad("Данные тома хранятся на одном устройстве, поэтому для проекта с томом необходимо выбрать устройство")
		}
		if replicas != 1 {
			return bad("Проект с томом может работать только в одной копии")
		}
	}
	if c.Device != "" && !safeName.MatchString(c.Device) {
		return bad("Некорректное имя устройства")
	}
	return nil
}

// detectBuilders reports which container builders this device can run.
func detectBuilders() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").Run(); err != nil {
		log.Print("docker: not available (", err, ")")
		return nil
	}
	list := []string{"image", "dockerfile"}
	for tool, builder := range map[string]string{"nixpacks": "nixpacks", "railpack": "railpack", "pack": "buildpacks"} {
		if _, err := exec.LookPath(tool); err == nil {
			list = append(list, builder)
		}
	}
	return list
}

// cleanupContainers removes containers left by an earlier run of this agent.
func cleanupContainers(agent string) {
	out, err := exec.Command("docker", "ps", "-aq", "--filter", "label=orbita.agent="+agent).Output()
	if err != nil {
		return
	}
	if ids := strings.Fields(string(out)); len(ids) > 0 {
		exec.Command("docker", append([]string{"rm", "-f"}, ids...)...).Run()
		log.Printf("docker: removed %d containers left from an earlier run", len(ids))
	}
}

// imageTag names the image built from a deployment source.
func imageTag(s replicaSpec) string {
	if s.Builder == "image" {
		return s.Image
	}
	return "orbita-" + s.Name + ":" + s.Module[:12] + "-" + s.Builder
}

// buildCommand returns the command that builds the image in dir.
func buildCommand(s replicaSpec, dir string) []string {
	tag := imageTag(s)
	switch s.Builder {
	case "dockerfile":
		return []string{"docker", "build", "-t", tag, "-f", filepath.Join(dir, filepath.FromSlash(s.Dockerfile)), dir}
	case "nixpacks":
		return []string{"nixpacks", "build", dir, "--name", tag}
	case "railpack":
		return []string{"railpack", "build", dir, "--name", tag}
	case "buildpacks":
		return []string{"pack", "build", tag, "--path", dir, "--builder", buildpacksBuilder}
	}
	return []string{"docker", "pull", tag}
}

// runArgs builds the docker run arguments for a replica.
func runArgs(s replicaSpec, agent, name string, port int, volumeDir string) []string {
	args := []string{"run", "--rm", "--name", name, "--label", "orbita.agent=" + agent, "--label", "orbita.replica=" + s.ID,
		"-p", fmt.Sprintf("127.0.0.1:%d:%d", port, s.Port), "--memory", fmt.Sprintf("%dm", s.MiB), "--memory-swap", fmt.Sprintf("%dm", s.MiB),
		"-e", fmt.Sprintf("PORT=%d", s.Port), "-e", "BASE_PATH=" + s.Prefix, "-e", "ORBITA_SERVICE=" + s.Name}
	if s.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(s.CPU))
	}
	for k, v := range s.Env {
		args = append(args, "-e", k+"="+v)
	}
	if s.Volume != "" && volumeDir != "" {
		args = append(args, "-v", volumeDir+":"+s.Volume)
	}
	return append(args, imageTag(s))
}

// startContainer builds the image if needed and runs one container.
func (h *hoster) startContainer(s replicaSpec, dir string, port int, out io.Writer) (func(), <-chan error, error) {
	tag := imageTag(s)
	// The image build is part of the deployment's build log in the panel.
	stream := newLogStream(h.base, h.key, h.node, "replica="+s.ID)
	defer stream.Close()
	blog := io.MultiWriter(out, stream)
	fmt.Fprintf(stream, "Образ %s на устройстве %s (%s)\n", tag, h.node.Name, builderTitle(s.Builder))
	have := exec.Command("docker", "image", "inspect", tag).Run() == nil
	if s.Builder == "image" || !have {
		cmd := buildCommand(s, dir)
		fmt.Fprintf(blog, "$ %s\n", strings.Join(cmd, " "))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		build := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		build.Stdout, build.Stderr = blog, blog
		start := time.Now()
		err := build.Run()
		cancel()
		if err != nil && !(s.Builder == "image" && have) {
			fmt.Fprintf(stream, "\nОшибка: сборка образа завершилась ошибкой: %v\n", err)
			return nil, nil, fmt.Errorf("сборка образа завершилась ошибкой: %w", err)
		}
		if err != nil {
			fmt.Fprintf(stream, "\nНе удалось обновить образ (%v); используется версия из кэша устройства\n", err)
		} else {
			fmt.Fprintf(stream, "\nОбраз подготовлен за %s\n", time.Since(start).Round(time.Second))
		}
	} else {
		fmt.Fprintln(stream, "Образ найден в кэше устройства, повторная сборка не требуется")
	}
	fmt.Fprintln(stream, "Запуск контейнера")
	volume := ""
	if s.Volume != "" {
		volume = workDir(filepath.Join("volumes", s.Service))
	}
	name := "orbita-" + strings.ToLower(s.ID)
	exec.Command("docker", "rm", "-f", name).Run()
	args := runArgs(s, h.node.Name, name, port, volume)
	run := exec.Command("docker", args...)
	run.Stdout, run.Stderr = out, out
	if err := run.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() {
		err := run.Wait()
		if err == nil {
			err = errors.New("контейнер завершил работу")
		}
		done <- err
	}()
	stop := func() {
		exec.Command("docker", "rm", "-f", name).Run()
		run.Process.Kill()
	}
	return stop, done, nil
}

func builderTitle(b string) string {
	switch b {
	case "dockerfile":
		return "Dockerfile"
	case "nixpacks":
		return "Nixpacks"
	case "railpack":
		return "Railpack"
	case "buildpacks":
		return "Cloud Native Buildpacks"
	case "image":
		return "готовый образ"
	}
	return b
}

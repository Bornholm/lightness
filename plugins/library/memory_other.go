//go:build !linux

package main

func limitMemory(int, uint64) {}

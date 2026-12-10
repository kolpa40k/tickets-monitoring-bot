@echo off
cd /d "%~dp0"
if not exist ".env" (
  copy ".env.example" ".env" >nul
  echo Fill in the two API tokens in .env, save and close Notepad.
  notepad ".env"
)
FlightWatcher.exe
echo.
echo Bot stopped. See the messages above.
pause
